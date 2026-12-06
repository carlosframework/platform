package console

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

const labelMoveID = "mv_abcdefghijklmnopqrstuvwxyz"

// writeRegionEdges names the console's home ie and writes the edges files
// the boxes publish: box A (the console's box, the home's "") in
// eu-west-1, box B in uk (eu-west-2), and a box in au (ap-southeast-2)
// that hosts nothing. Written after setUp, so the create door's placement
// gate saw the fixture exactly as remoteinstances_test.go builds it.
func writeRegionEdges(t *testing.T, tb *twoBoxes) {
	t.Helper()
	tb.fx.srv.cfg.HomeRegion = "ie"
	putRegionEdges(t, tb.fx.rel, status.Label("box-a"), "", "eu-west-1")
	putRegionEdges(t, tb.fx.rel, status.Label("box-b"), "uk", "eu-west-2")
	putRegionEdges(t, tb.fx.rel, status.Label("box-c"), "au", "ap-southeast-2")
}

func loadRegionLabels(t *testing.T, tb *twoBoxes) {
	t.Helper()
	if !tb.fx.srv.refreshRegionNames(context.Background(), nil, time.Now()) {
		t.Fatal("the region names were not read")
	}
}

func publishRegionEdges(t *testing.T, tb *twoBoxes) {
	t.Helper()
	writeRegionEdges(t, tb)
	loadRegionLabels(t, tb)
}

func (tb *twoBoxes) text(t *testing.T, path string) string {
	t.Helper()
	return html.UnescapeString(tb.page(t, path))
}

func TestRegionLabelsOnRunningInstanceAndFlow(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	publishRegionEdges(t, tb)

	running := tb.text(t, "/apps/shop/instances")
	for _, want := range []string{"<th scope=\"col\">Region</th>", "Dublin (IE)", "London (UK)"} {
		if !strings.Contains(running, want) {
			t.Fatalf("Running lacks %q:\n%s", want, running)
		}
	}
	if inst := tb.text(t, "/apps/shop/instances/"+remoteHost); !strings.Contains(inst, "<dt>Region</dt><dd>London (UK)") {
		t.Fatalf("instance page lacks the Region fact:\n%s", inst)
	}
	if ov := tb.text(t, "/apps/shop"); !strings.Contains(ov, remoteHost) || !strings.Contains(ov, "London (UK)") {
		t.Fatalf("overview addresses lack the label:\n%s", ov)
	}
}

// TestRegionLabelsShowAMoveInFlight: the label stays the record's region,
// with the phrase beside it (§3.3).
func TestRegionLabelsShowAMoveInFlight(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	publishRegionEdges(t, tb)
	if _, err := provision.SetRecordMove(context.Background(), tb.fx.rel, tb.sqid, "shop", remoteHost,
		provision.OfflineStart(labelMoveID, "uk", "au", "ops@example.com", time.Now())); err != nil {
		t.Fatal(err)
	}
	running := tb.text(t, "/apps/shop/instances")
	if !strings.Contains(running, "London (UK)") || !strings.Contains(running, "moving to Sydney (AU)") {
		t.Fatalf("Running lacks the label and move phrase:\n%s", running)
	}
	if inst := tb.text(t, "/apps/shop/instances/"+remoteHost); !strings.Contains(inst, "moving to Sydney (AU)") {
		t.Fatalf("instance page lacks the move phrase:\n%s", inst)
	}
}

// TestRegionLabelsBeforeTheMapIsRead: Review Focus 2 on a page: codes.
func TestRegionLabelsBeforeTheMapIsRead(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	writeRegionEdges(t, tb) // home named, files written, map never read
	running := tb.text(t, "/apps/shop/instances")
	if strings.Contains(running, "London (UK)") || !strings.Contains(running, ">uk<") {
		t.Fatalf("before a read the label must be the code:\n%s", running)
	}
}

func TestRegionLabelsOnAccountOverviewSettingsDeployments(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	now := time.Now()
	if _, err := tb.fx.st.CreateAppInRegion(5151, "blog", "paul@keymail.dev", "uk", "timezone", now); err != nil {
		t.Fatal(err)
	}
	publishRegionEdges(t, tb)

	home := tb.text(t, "/")
	// The row's region fact carries its hidden "Region" label, the stored
	// region and the instances elsewhere.
	for _, want := range []string{`<span class="visually-hidden">Region</span> Dublin (IE)`, "also in London (UK): 1 instance", "London (UK)"} {
		if !strings.Contains(home, want) {
			t.Fatalf("account app list lacks %q:\n%s", want, home)
		}
	}
	ov := tb.text(t, "/apps/shop")
	for _, want := range []string{"<h2>Region</h2>", "Dublin (IE)", "also in London (UK): 1 instance"} {
		if !strings.Contains(ov, want) {
			t.Fatalf("overview lacks %q:\n%s", want, ov)
		}
	}
	if st := tb.text(t, "/apps/shop/settings"); !strings.Contains(st, "This app's region is Dublin (IE).") ||
		!strings.Contains(st, "See Running to find where new instances start.") {
		t.Fatalf("Settings lacks the region section:\n%s", st)
	}
	if st := tb.text(t, "/apps/blog/settings"); !strings.Contains(st, "This app's region is London (UK).") ||
		!strings.Contains(st, "From your timezone when the app was created.") {
		t.Fatalf("blog's Settings lacks its region and source:\n%s", st)
	}
	if dep := tb.text(t, "/apps/shop/releases"); !strings.Contains(dep, "1 in Dublin (IE), 1 in London (UK)") {
		t.Fatalf("Deployments lacks the regions with the count:\n%s", dep)
	}
}

// TestDeploymentsNameTheOneRegion (labels 9): one region still says where.
func TestDeploymentsNameTheOneRegion(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	publishRegionEdges(t, tb)
	if dep := tb.text(t, "/apps/shop/releases"); !strings.Contains(dep, "1 in London (UK)") {
		t.Fatalf("Deployments with one region:\n%s", dep)
	}
}

// TestLegacyFleetPlacementOnPages (labels R3-3): empty store placement,
// rows carrying fleet/private.
func TestLegacyFleetPlacementOnPages(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	if _, err := tb.fx.st.CreateAppIn(5151, "legacy", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	regA, err := registry.Open(tb.fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := regA.Upsert(registry.Route{Host: "legacy.shop.example.com", Kind: "instance", App: "legacy",
		Account: tb.sqid, Region: "fleet/private"}); err != nil {
		t.Fatal(err)
	}
	publishRegionEdges(t, tb)
	if home := tb.text(t, "/"); !strings.Contains(home, "fleet private") {
		t.Fatalf("account app list:\n%s", home)
	}
	if ov := tb.text(t, "/apps/legacy"); !strings.Contains(ov, "fleet private") {
		t.Fatalf("overview:\n%s", ov)
	}
	if st := tb.text(t, "/apps/legacy/settings"); !strings.Contains(st, "This app runs on your fleet private.") {
		t.Fatalf("Settings:\n%s", st)
	}
}

// TestStoredRegionUnknownOnPages (spec §3.4): a stored region that cannot be
// read is a dash in the account list and the overview tile, and Settings
// says it could not read where the app runs; never the home, never a stale
// guess. A registry that cannot be read fails these pages in Assemble before
// any label, exactly as at the base (Declined plan findings, #2); /list's
// dash for an unreadable registry is Task 8's TestAppListCarriesStoredRegions.
func TestStoredRegionUnknownOnPages(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	publishRegionEdges(t, tb)
	tb.fx.srv.appRegionOf = func(int64, string) (string, string, error) {
		return "", "", errors.New("database is locked")
	}
	home := tb.text(t, "/")
	if !strings.Contains(home, `data-app-name="shop"`) || strings.Contains(home, "Dublin (IE)") || strings.Contains(home, "also in") ||
		strings.Contains(home, `<span class="visually-hidden">Region</span>`) {
		t.Fatalf("account list with the stored region unread:\n%s", home)
	}
	ov := tb.text(t, "/apps/shop")
	if !strings.Contains(ov, "<h2>Region</h2>\n    <p class=\"tile-value\">—</p>") {
		t.Fatalf("overview tile with the stored region unread:\n%s", ov)
	}
	st := tb.text(t, "/apps/shop/settings")
	if !strings.Contains(st, "Could not read where this app runs.") || strings.Contains(st, "This app's region is") {
		t.Fatalf("Settings with the stored region unread:\n%s", st)
	}
}

// blog has no instances manifest, so it is not pooled and appDefault
// answers available for the home. (shop's manifest is pooled and its
// allow-list does not name the home's "", so shop's tab says nothing.)
func TestRunningPlacementLineAlwaysNamesTheRegion(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	if _, err := tb.fx.st.CreateAppIn(5151, "blog", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	publishRegionEdges(t, tb)
	running := tb.text(t, "/apps/blog/instances")
	// labels 9: a home app is told where it starts even with no sibling
	// eligible to tell it apart from.
	if !strings.Contains(running, "New instances start in Dublin (IE), this app's region.") {
		t.Fatalf("Running lacks C7 with the label:\n%s", running)
	}
}

// TestRunningPooledPlacementLines (spec §5 row 5; Astra plan finding 7): a
// pooled app's new instances start in the home, so Running says so with the
// home's label, and says when they cannot (the manifest's allow-list leaves
// the home out), never nothing.
func TestRunningPooledPlacementLines(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	if _, err := tb.fx.st.CreateAppIn(5151, "cart", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(context.Background(), tb.fx.rel, tb.sqid, "cart",
		provision.Manifest{Schema: 1, App: "cart", Domain: "cart.example.com", Pool: "shop", Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	publishRegionEdges(t, tb)
	if got := tb.text(t, "/apps/cart/instances"); !strings.Contains(got, "New pooled instances start in Dublin (IE).") {
		t.Fatalf("a pooled app the home may take:\n%s", got)
	}
	// shop's manifest is pooled with the allow-list ie, uk: the home's ""
	// is not on it, so a pooled create cannot land.
	if got := tb.text(t, "/apps/shop/instances"); !strings.Contains(got,
		"New pooled instances can't start in Dublin (IE) right now. Pass a region to place one elsewhere.") {
		t.Fatalf("a pooled app the home may not take:\n%s", got)
	}
}

// TestRunningPlacementLineWithNoHomeNamed: Review Focus 5.
func TestRunningPlacementLineWithNoHomeNamed(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	if _, err := tb.fx.st.CreateAppIn(5151, "blog", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	loadRegionLabels(t, tb) // no home named, no edges files
	running := tb.text(t, "/apps/blog/instances")
	// The page's script has "()" of its own, so the check for an empty
	// code reads the region line alone.
	line := regexp.MustCompile(`<p id="app-region-line"[^>]*>([^<]*)</p>`).FindStringSubmatch(running)
	if line == nil || line[1] != "New instances start in the home region, this app's region." || strings.Contains(line[1], "()") {
		t.Fatalf("Running with no home named:\n%s", running)
	}
}

// The placement form moved from Running to Settings' Placement section on
// main (ed03ca7d); its button is RC-14 there.
func TestPlacementFleetButtonSaysChangeFleet(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	regA, err := registry.Open(tb.fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	// The account owns a fleet, so its owner sees the placement form.
	if _, err := regA.CreateFleet(registry.Fleet{Name: "private", Account: tb.sqid, CreatedAt: time.Now().Unix()}); err != nil {
		t.Fatal(err)
	}
	placement := tb.text(t, "/apps/shop/settings/placement")
	if !strings.Contains(placement, ">Change fleet</button>") || strings.Contains(placement, ">Move</button>") {
		t.Fatalf("the placement form's fleet button:\n%s", placement)
	}
}

func TestActivityCreateLineNamesTheLabel(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	publishRegionEdges(t, tb)
	tb.fx.srv.cfg.AppRegions = true
	historyActive(tb.fx.srv)
	c, csrf := signInAs(t, tb.fx, "paul@keymail.dev", "code-labels-create")
	status, _, _ := postForm(t, c, tb.fx.ts.URL+"/a/"+tb.sqid+"/apps/new",
		url.Values{"csrf": {csrf}, "name": {"cart"}, "region": {"uk"}})
	if status != http.StatusSeeOther {
		t.Fatalf("create = %d", status)
	}
	events, err := tb.fx.st.Events(5151, "cart", 5)
	if err != nil || len(events) == 0 || !strings.Contains(events[0].Detail, "created app cart in London (UK)") {
		t.Fatalf("activity = %+v %v", events, err)
	}
}

func TestFleetPagesUseTheBoxMap(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	publishRegionEdges(t, tb)
	if err := tb.fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fleet := status.Fleet{GeneratedAt: time.Now(),
		Boxes: []status.FleetBox{{Label: status.Label("box-b"), Region: "eu-ish"}, {Label: "box-unknown", Region: "far away"}},
		Apps:  []status.FleetApp{{Name: "shop", Instances: 1, Healthy: true, Channel: "stable", Version: "v3"}}}
	raw, _ := json.Marshal(fleet)
	if _, err := tb.fx.rel.Put(context.Background(), "status/fleet.json", raw, ""); err != nil {
		t.Fatal(err)
	}
	page := tb.textAt(t, "/fleet/boxes")
	for _, want := range []string{"London (UK)", "far away", "Dublin (IE)"} { // box B, an unknown box's word, shop's stored region
		if !strings.Contains(page, want) {
			t.Fatalf("platform fleet page lacks %q:\n%s", want, page)
		}
	}
	if acct := tb.text(t, "/fleet"); !strings.Contains(acct, "London (UK)") || !strings.Contains(acct, "far away") {
		t.Fatalf("account fleet chips:\n%s", acct)
	}
}

// textAt GETs a path outside the account prefix.
func (tb *twoBoxes) textAt(t *testing.T, path string) string {
	t.Helper()
	status, loc, body := get(t, tb.browser, tb.fx.ts.URL+path)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d -> %q", path, status, loc)
	}
	return html.UnescapeString(body)
}
