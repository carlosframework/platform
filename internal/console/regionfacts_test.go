package console

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/registry"
)

// TestRegionFactsByCase is §10's §3.4 list: an unpooled app, a pooled app
// storing uk, a fleet app, a legacy route-only fleet app, an unread
// registry. All of it from SQLite and rows in hand: zero store calls.
func TestRegionFactsByCase(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.HomeRegion = "ie"
	putRegionEdges(t, fx.rel, "box-ie", "", "eu-west-1")
	putRegionEdges(t, fx.rel, "box-uk", "uk", "eu-west-2")
	fx.srv.refreshRegionNames(context.Background(), nil, time.Now())
	cs := &opCountStore{Store: fx.rel} // Task 4: every Store method counted
	fx.srv.cfg.Releases = cs
	now := time.Now()
	acct := &Account{ID: OpsAccountID, Sqid: fx.sqid}
	mustCreate := func(app, region, source string) {
		if _, err := fx.st.CreateAppInRegion(OpsAccountID, app, "paul@keymail.dev", region, source, now); err != nil {
			t.Fatal(err)
		}
	}
	mustCreate("shop", "", "default")
	mustCreate("blog", "uk", "timezone") // a pooled manifest would not change this: the manifest is never read
	mustCreate("cart", "", "chosen")
	if err := fx.st.SetAppPlacement(OpsAccountID, "cart", "fleet/private"); err != nil {
		t.Fatal(err)
	}
	mustCreate("legacy", "", "")
	legacyRows := []registry.Route{{Host: "legacy.shop.example.com", Kind: "instance", App: "legacy", Account: fx.sqid, Region: "fleet/private"}}

	for _, c := range []struct {
		app            string
		routes         []registry.Route
		routesOK       bool
		text, sentence string
		source         string
	}{
		{"shop", nil, true, "Dublin (IE)", "This app's region is Dublin (IE).", "The platform default."},
		{"blog", nil, true, "London (UK)", "This app's region is London (UK).", "From your timezone when the app was created."},
		{"cart", nil, true, "fleet private", "This app runs on your fleet private.", ""},
		{"legacy", legacyRows, true, "fleet private", "This app runs on your fleet private.", ""},
		{"legacy", nil, false, "", "", ""},
		{"cart", nil, false, "fleet private", "This app runs on your fleet private.", ""}, // the store's placement needs no registry
	} {
		f := fx.srv.regionFactsFor(context.Background(), acct, c.app, fleetFromRoutes(c.routes, fx.sqid, c.app), c.routesOK)
		if f.Text() != c.text || f.Sentence() != c.sentence || f.SourceSentence() != c.source {
			t.Errorf("%s (registry read %v): %q / %q / %q, want %q / %q / %q", c.app, c.routesOK,
				f.Text(), f.Sentence(), f.SourceSentence(), c.text, c.sentence, c.source)
		}
	}
	if n := cs.total(); n != 0 {
		t.Fatalf("the stored-region facts made %d store calls, want 0", n)
	}
}

// TestFleetFromRoutesIsAppPlacementsFallback pins appPlacement's legacy
// route fallback (TestAppPlacementFallsBackToRouteWhenStoreEmpty's shape,
// with neutral names) to the shared function, and its account and app scope.
func TestFleetFromRoutesIsAppPlacementsFallback(t *testing.T) {
	fx := newConsoleFixture(t)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "legacy", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	reg := openTestReg(t, fx)
	for _, rt := range []registry.Route{
		{Host: "other.shop.example.com", Kind: "instance", App: "legacy", Account: "bac", Region: "fleet/theirs"},
		{Host: "sibling.shop.example.com", Kind: "instance", App: "shop", Account: fx.sqid, Region: "fleet/wrong"},
		{Host: "legacy.shop.example.com", Kind: "instance", App: "legacy", Account: fx.sqid, Region: "fleet/private"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	got, err := fx.srv.appPlacement(reg, &Account{ID: OpsAccountID, Sqid: fx.sqid}, "legacy")
	if err != nil || got != "fleet/private" {
		t.Fatalf("appPlacement = %q %v, want fleet/private", got, err)
	}
	routes, _ := reg.List()
	if got := fleetFromRoutes(routes, fx.sqid, "legacy"); got != "fleet/private" {
		t.Fatalf("fleetFromRoutes = %q", got)
	}
}

// TestFleetFromRoutesSplitOnForwardRows pins the one difference between the
// two folds over listed rows (fleet public routes, controller ruling 1): the
// display fold, fleetFromRoutes, reads a forward row's placement like any
// row's; appPlacement's legacy fold, legacyFleetFromRoutes, skips it, since
// a forward row is never a legacy placement. Both read only sqid/app's rows.
func TestFleetFromRoutesSplitOnForwardRows(t *testing.T) {
	routes := []registry.Route{
		{Host: "other.example.com", Kind: "instance", App: "shop", Account: "baj", Region: "fleet/theirs"},
		{Host: "shop.example.com", Kind: registry.KindForward, App: "shop", Account: "bah", Region: "fleet/home"},
	}
	if got := fleetFromRoutes(routes, "bah", "shop"); got != "fleet/home" {
		t.Errorf("fleetFromRoutes = %q, want fleet/home from the forward row", got)
	}
	if got := legacyFleetFromRoutes(routes, "bah", "shop"); got != "" {
		t.Errorf("legacyFleetFromRoutes = %q, want empty: a forward row is not a legacy placement", got)
	}
	routes = append(routes, registry.Route{Host: "legacy.example.com", Kind: "instance", App: "shop", Account: "bah", Region: "fleet/private"})
	if got := legacyFleetFromRoutes(routes, "bah", "shop"); got != "fleet/private" {
		t.Errorf("legacyFleetFromRoutes = %q, want fleet/private from the instance row", got)
	}
}

func TestRegistryRoutesSeamAndFailure(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.listRoutes = func() ([]registry.Route, error) { return nil, errors.New("registry unreadable") }
	if _, ok := fx.srv.registryRoutes(); ok {
		t.Fatal("an unreadable registry reads as read")
	}
	fx.srv.listRoutes = nil
	fx.srv.cfg.Registry = ""
	if _, ok := fx.srv.registryRoutes(); ok {
		t.Fatal("a console with no registry reads as read (and would have made a temp database)")
	}
}

func TestElsewhereCounts(t *testing.T) {
	n := regionlabel.NamesFrom(edgesSnapOf("ie:eu-west-1", "uk:eu-west-2", "au:ap-southeast-2"), "ie")
	row := func(acct, code string, everywhere bool) RouteView {
		l := regionlabel.ForCode(code, "ie", n)
		if everywhere {
			l.Everywhere, l.Text = true, "every region"
		}
		return RouteView{Account: acct, Region: l}
	}
	stored := appRegionFacts{Known: true, Label: regionlabel.ForCode("", "ie", n)}
	routes := []RouteView{
		row("bab", "", false), row("bab", "uk", false), row("bab", "uk", false), row("bab", "au", false),
		row("bab", "uk", true),  // served everywhere: not "elsewhere"
		row("bac", "uk", false), // another account's row: never counted
	}
	got := elsewhereCounts(routes, "bab", stored)
	if len(got) != 2 || got[0].Line() != "also in London (UK): 2 instances" || got[1].Line() != "also in Sydney (AU): 1 instance" {
		t.Fatalf("elsewhere = %+v", got)
	}
	if elsewhereCounts(routes, "bab", appRegionFacts{}) != nil {
		t.Fatal("an unknown stored region has no elsewhere")
	}
}

// edgesSnapOf builds a snapshot from "code:aws" pairs, the home's code
// written as its name.
func edgesSnapOf(pairs ...string) edgesSnapshot {
	var s edgesSnapshot
	s.Complete = true
	for i, p := range pairs {
		code, aws, _ := strings.Cut(p, ":")
		s.Files = append(s.Files, edgesFilePlacementView{V: 1, Box: "box-" + string(rune('a'+i)), Placement: code, Region: aws})
	}
	return s
}

func TestRegionLabelCopyHasNoEmDash(t *testing.T) {
	for _, s := range regionLabelCopy.all() {
		if strings.ContainsRune(s, '—') {
			t.Errorf("em dash in %q", s)
		}
	}
}

func TestLivePlacesNamedAndFleetAppRegions(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.HomeRegion = "ie"
	putRegionEdges(t, fx.rel, "box-uk", "uk", "eu-west-2")
	fx.srv.refreshRegionNames(context.Background(), nil, time.Now())
	now := time.Now()
	if err := fx.st.CreateAccount(6161, accountSqid(6161), "Other", "o@example.com", now); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id          int64
		app, region string
	}{{OpsAccountID, "shop", "uk"}, {OpsAccountID, "blog", ""}, {6161, "blog", "uk"}, {6161, "cart", "uk"}} {
		if _, err := fx.st.CreateAppInRegion(c.id, c.app, "paul@keymail.dev", c.region, "chosen", now); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := fx.st.LivePlacesNamed([]string{"shop", "blog"})
	if err != nil || len(rows) != 3 {
		t.Fatalf("LivePlacesNamed = %+v %v", rows, err)
	}
	got := fx.srv.fleetAppRegions([]string{"shop", "blog", "cart", "missing"})
	if got["shop"] != "London (UK)" || got["cart"] != "London (UK)" {
		t.Fatalf("fleet app regions = %v", got)
	}
	if _, has := got["blog"]; has {
		t.Fatalf("blog is in two accounts with two regions: it must show a dash, got %q", got["blog"])
	}
}
