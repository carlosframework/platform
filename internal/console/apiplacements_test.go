package console

// The placements GET (apiplacements.go, #447 Task 1): for one alias claim,
// which boxes serve its target, at which addresses, and whether the region
// is ready for DNS. Every test goes through the real console server, the
// real claim writer, real heartbeats (status.WriteBox) and edges files in
// the shape a box publishes them.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/status"
)

// placementsURL is the placements GET for host on app shop.
func placementsURL(fx *consoleFixture, app, host string) string {
	return domainsURL(fx, fx.sqid, app) + "/" + host + "/placements"
}

// putServingEdges writes box's edges file publishing route under home, as
// the box's own edges writer does: v1, its EIP, the AWS region, its
// placement code and the route's host entry.
func putServingEdges(t *testing.T, fx *consoleFixture, box, eip, placement, route string) {
	t.Helper()
	hosts := map[string]edgesfile.Host{}
	if route != "" {
		hosts[route] = edgesfile.Host{Role: edgesfile.RoleHome}
	}
	body, err := json.Marshal(map[string]any{"v": 1, "box": box, "eip": eip, "region": "eu-west-1",
		"placement": placement, "hosts": hosts})
	if err != nil {
		t.Fatal(err)
	}
	putFixtureObject(t, fx.rel, edgesfile.Key(box), body)
}

// attachShopClaim writes the alias claim host -> route for account/app
// through the real claim writer.
func attachShopClaim(t *testing.T, fx *consoleFixture, account, app, host, route string) {
	t.Helper()
	if _, _, err := domains.AttachClaim(context.Background(), fx.rel, domains.Claim{
		Host: host, Account: account, App: app, Route: route,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
}

type placementsResp struct {
	Host       string `json:"host"`
	Mode       string `json:"mode"`
	Route      string `json:"route"`
	Placements []struct {
		Region string          `json:"region"`
		Target string          `json:"target"`
		Ready  bool            `json:"ready"`
		Reason string          `json:"reason"`
		Boxes  json.RawMessage `json:"boxes"`
	} `json:"placements"`
}

type placementsBoxResp struct {
	Box       string `json:"box"`
	EIP       string `json:"eip"`
	AWSRegion string `json:"aws_region"`
	Release   string `json:"release"`
	Counted   bool   `json:"counted"`
}

func getPlacements(t *testing.T, fx *consoleFixture, token, host string) placementsResp {
	t.Helper()
	code, _, out := rawReq(t, http.MethodGet, placementsURL(fx, "shop", host), token, "")
	if code != http.StatusOK {
		t.Fatalf("placements GET %s = %d %s, want 200", host, code, out)
	}
	var got placementsResp
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("placements body %s: %v", out, err)
	}
	if len(got.Placements) != 1 {
		t.Fatalf("placements = %s, want one entry for a single-mode claim", out)
	}
	return got
}

func TestPlacementsGetSingleModeReadiness(t *testing.T) {
	fx, token, _ := rootfsDoorWorldToken(t, "code-placements-single")
	fx.srv.cfg.HomeRegion = "ie"
	now := time.Now()
	attachShopClaim(t, fx, fx.sqid, "shop", "shop.example.com", "shop-ie.example.net")
	writeFleetBoxOn(t, fx, "", "annie", "eu-west-1", true, now, "v0.30.2")
	putServingEdges(t, fx, "annie", "203.0.113.10", "", "shop-ie.example.net")
	// betty names the route too, but its heartbeat is an hour old: a retired
	// box's file is never a serving box.
	writeFleetBoxOn(t, fx, "", "betty", "eu-west-1", true, now.Add(-time.Hour), "v0.30.2")
	putServingEdges(t, fx, "betty", "203.0.113.11", "", "shop-ie.example.net")

	got := getPlacements(t, fx, token, "shop.example.com")
	if got.Host != "shop.example.com" || got.Mode != "single" || got.Route != "shop-ie.example.net" {
		t.Fatalf("answer = %+v, want single mode for shop.example.com -> shop-ie.example.net", got)
	}
	p := got.Placements[0]
	if p.Region != "ie" || p.Target != "shop-ie.example.net" || !p.Ready || p.Reason != "" {
		t.Fatalf("placement = %+v, want ie, shop-ie.example.net, ready", p)
	}
	var boxes []placementsBoxResp
	if err := json.Unmarshal(p.Boxes, &boxes); err != nil {
		t.Fatal(err)
	}
	want := placementsBoxResp{Box: "annie", EIP: "203.0.113.10", AWSRegion: "eu-west-1", Release: "v0.30.2", Counted: true}
	if len(boxes) != 1 || boxes[0] != want {
		t.Fatalf("boxes = %+v, want [%+v] (betty's heartbeat is stale)", boxes, want)
	}

	// annie publishes no address: it still serves, but nothing counts.
	putServingEdges(t, fx, "annie", "", "", "shop-ie.example.net")
	got = getPlacements(t, fx, token, "shop.example.com")
	p = got.Placements[0]
	if p.Ready || p.Reason != reasonNoAddress {
		t.Fatalf("placement = %+v, want not ready, %q", p, reasonNoAddress)
	}
	boxes = nil
	if err := json.Unmarshal(p.Boxes, &boxes); err != nil {
		t.Fatal(err)
	}
	if len(boxes) != 1 || boxes[0].Box != "annie" || boxes[0].Counted {
		t.Fatalf("boxes = %+v, want annie listed and not counted", boxes)
	}

	// Nothing serves the route at all.
	putServingEdges(t, fx, "annie", "203.0.113.10", "", "")
	putServingEdges(t, fx, "betty", "203.0.113.11", "", "")
	got = getPlacements(t, fx, token, "shop.example.com")
	p = got.Placements[0]
	if p.Ready || p.Reason != reasonNoServingBox || p.Region != "" || p.Target != "shop-ie.example.net" {
		t.Fatalf("placement = %+v, want not ready, %q, no region", p, reasonNoServingBox)
	}
	if string(p.Boxes) != "[]" {
		t.Fatalf("boxes = %s, want [] (never null)", p.Boxes)
	}
}

// A first-route claim (no Route) targets the host itself.
func TestPlacementsGetFirstRouteClaimTargetsItsHost(t *testing.T) {
	fx, token, _ := rootfsDoorWorldToken(t, "code-placements-first")
	attachShopClaim(t, fx, fx.sqid, "shop", "shop.example.com", "")
	got := getPlacements(t, fx, token, "shop.example.com")
	if got.Route != "shop.example.com" || got.Placements[0].Target != "shop.example.com" ||
		got.Placements[0].Reason != reasonNoServingBox {
		t.Fatalf("answer = %+v, want the host as its own target", got)
	}
}

// Every not-found shape answers the bytes the per-host GET gives a hostname
// nobody claimed, so this door is no existence oracle either.
func TestPlacementsGetAnswersTheFamilyNotFound(t *testing.T) {
	fx, token, _ := rootfsDoorWorldToken(t, "code-placements-404")
	ctx := context.Background()
	attachShopClaim(t, fx, "zzz", "shop", "theirs.example.com", "theirs.example.net")
	attachShopClaim(t, fx, fx.sqid, "kass", "kass.example.com", "kass.example.net")
	// An instance catch-all this app holds: the per-host GET answers it,
	// the placements GET does not.
	body, err := json.Marshal(domains.Claim{Schema: 1, Host: "*.example.com", Account: fx.sqid, App: "shop", Instances: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(ctx, domains.ClaimKey("*.example.com"), body, ""); err != nil {
		t.Fatal(err)
	}

	wantCode, _, wantBody := rawReq(t, http.MethodGet, domainGetURL(fx, fx.sqid, "shop", "nobody.example.com"), token, "")
	if wantCode != http.StatusNotFound {
		t.Fatalf("baseline GET = %d %s, want 404", wantCode, wantBody)
	}
	for _, host := range []string{"theirs.example.com", "kass.example.com", "*.example.com", "nobody.example.com"} {
		code, _, out := rawReq(t, http.MethodGet, placementsURL(fx, "shop", host), token, "")
		if code != wantCode || out != wantBody {
			t.Errorf("placements %s = %d %q, want %d %q", host, code, out, wantCode, wantBody)
		}
	}
}

func TestPlacementsGetUnreadableSnapshot(t *testing.T) {
	fx, token, _ := rootfsDoorWorldToken(t, "code-placements-503")
	attachShopClaim(t, fx, fx.sqid, "shop", "shop.example.com", "shop-ie.example.net")
	fx.srv.cfg.Releases = assetEdgesFailStore{Store: fx.rel}
	code, _, out := rawReq(t, http.MethodGet, placementsURL(fx, "shop", "shop.example.com"), token, "")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("placements GET = %d %s, want 503", code, out)
	}
	var e struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &e); err != nil || e.Error != placementsUnreadableMsg {
		t.Fatalf("body = %s, want the RD-22 sentence", out)
	}
}

// boxAtRegionalFloor reads the heartbeat's release against the floor;
// missing or unparseable is below.
func TestBoxAtRegionalFloor(t *testing.T) {
	for rel, want := range map[string]bool{"v0.30.2": false, "v0.31.0": true, "v0.31.4": true, "v1.0.0": true, "": false, "dev": false} {
		if got := boxAtRegionalFloor(status.Box{Metrics: &status.BoxMetrics{Release: rel}}); got != want {
			t.Errorf("boxAtRegionalFloor(%q) = %v, want %v", rel, got, want)
		}
	}
	if boxAtRegionalFloor(status.Box{}) {
		t.Error("a heartbeat with no metrics is at the floor")
	}
}

// putRegionalWorldClaim writes the world's regional claim on rdHost (ie and
// uk, Route rdIE) through the real claim writer, created at created.
func (w *regionalWorld) putRegionalWorldClaim(t *testing.T, created time.Time) {
	t.Helper()
	c := domains.Claim{Host: rdHost, Account: w.fx.sqid, App: "shop", Route: rdIE,
		CreatedAt: created.UTC().Format(time.RFC3339), CreatedBy: "paul@keymail.dev",
		Placements: []domains.Placement{{Region: "", Host: rdIE}, {Region: "uk", Host: rdUK}}}
	if changed, err := domains.SetClaimPlacements(context.Background(), w.fx.rel, c, nil, ""); err != nil || !changed {
		t.Fatalf("SetClaimPlacements: changed=%v err=%v", changed, err)
	}
}

// regionalEntry is one placement of a regional GET, boxes decoded.
type regionalEntry struct {
	Region, Target string
	Ready          bool
	Reason         string
	Boxes          []placementsBoxResp
}

// getRegional is the placements GET of rdHost: its mode and route, and
// each entry in order.
func (w *regionalWorld) getRegional(t *testing.T) (placementsResp, []regionalEntry) {
	t.Helper()
	code, _, out := rawReq(t, http.MethodGet, placementsURL(w.fx, "shop", rdHost), w.token, "")
	if code != http.StatusOK {
		t.Fatalf("placements GET = %d %s, want 200", code, out)
	}
	var got placementsResp
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("placements body %s: %v", out, err)
	}
	entries := make([]regionalEntry, 0, len(got.Placements))
	for _, p := range got.Placements {
		e := regionalEntry{Region: p.Region, Target: p.Target, Ready: p.Ready, Reason: p.Reason}
		if err := json.Unmarshal(p.Boxes, &e.Boxes); err != nil || e.Boxes == nil {
			t.Fatalf("boxes %s: %v (never null)", p.Boxes, err)
		}
		entries = append(entries, e)
	}
	return got, entries
}

// requireRegionalStates fails unless the GET's two entries (ie, then uk)
// read as want: "" for ready, a reason otherwise.
func (w *regionalWorld) requireRegionalStates(t *testing.T, what, wantIE, wantUK string) []regionalEntry {
	t.Helper()
	got, entries := w.getRegional(t)
	if got.Mode != "regional" || got.Host != rdHost || got.Route != rdIE || len(entries) != 2 ||
		entries[0].Region != "ie" || entries[0].Target != rdIE || entries[1].Region != "uk" || entries[1].Target != rdUK {
		t.Fatalf("%s: answer = %+v %+v, want regional %s, ie=%s then uk=%s", what, got, entries, rdHost, rdIE, rdUK)
	}
	for i, want := range []string{wantIE, wantUK} {
		e := entries[i]
		if e.Ready != (want == "") || e.Reason != want {
			t.Errorf("%s: %s = ready %v reason %q, want reason %q", what, e.Region, e.Ready, e.Reason, want)
		}
	}
	return entries
}

// TestPlacementsGetRegionalReadiness (W8): each region of a regional claim
// is ready only from a fresh box in that region, at the floor, publishing
// the target under home and an EIP. No region stands in for another.
// Incomplete evidence, a real route at the name and a box that has not
// reported since the claim was created each hold every region at once.
func TestPlacementsGetRegionalReadiness(t *testing.T) {
	w := newRegionalWorld(t, "code-rdget-ready")
	w.putRegionalWorldClaim(t, time.Now().Add(-time.Minute))
	reset := func() {
		w.putBox(t, rdBox("annie", "", "203.0.113.10", rdIE))
		w.putBox(t, rdBox("betty", "uk", "203.0.113.20", rdUK))
	}

	entries := w.requireRegionalStates(t, "both serving", "", "")
	wantIE := placementsBoxResp{Box: "annie", EIP: "203.0.113.10", AWSRegion: "eu-west-1", Release: rdFloor(), Counted: true}
	wantUK := placementsBoxResp{Box: "betty", EIP: "203.0.113.20", AWSRegion: "eu-west-1", Release: rdFloor(), Counted: true}
	if len(entries[0].Boxes) != 1 || entries[0].Boxes[0] != wantIE || len(entries[1].Boxes) != 1 || entries[1].Boxes[0] != wantUK {
		t.Fatalf("boxes = %+v / %+v, want [%+v] / [%+v]", entries[0].Boxes, entries[1].Boxes, wantIE, wantUK)
	}

	// Per placement: uk's box below the floor, then without an address,
	// then serving nothing. ie stays ready throughout.
	old := rdBox("betty", "uk", "203.0.113.20", rdUK)
	old.Release = "v0.30.2"
	w.putBox(t, old)
	entries = w.requireRegionalStates(t, "uk below the floor", "", reasonBelowFloor)
	if b := entries[1].Boxes; len(b) != 1 || b[0].Box != "betty" || b[0].Counted || b[0].Release != "v0.30.2" {
		t.Fatalf("uk boxes = %+v, want betty listed, not counted", b)
	}
	w.putBox(t, rdBox("betty", "uk", "", rdUK))
	w.requireRegionalStates(t, "uk with no address", "", reasonNoAddress)
	// One box at the floor without an address beside one below it with
	// one: the region has a box at the floor, so the gap is the address.
	cara := rdBox("cara", "uk", "203.0.113.21", rdUK)
	cara.Release = "v0.30.2"
	w.putBox(t, cara)
	w.requireRegionalStates(t, "uk at the floor without an address, below it with one", "", reasonNoAddress)
	cara.At = time.Now().Add(-time.Hour) // retired: stale, ignored
	w.putBox(t, cara)
	w.putBox(t, rdBox("betty", "uk", "203.0.113.20"))
	w.requireRegionalStates(t, "uk serving nothing", "", reasonNoServingBox)

	// A ready ie never makes uk ready: annie (home) publishing uk's target
	// is not a box in uk.
	w.putBox(t, rdBox("annie", "", "203.0.113.10", rdIE, rdUK))
	w.requireRegionalStates(t, "uk's target served only from home", "", reasonNoServingBox)
	// A stale box in uk publishing the target does not count either.
	stale := rdBox("betty", "uk", "203.0.113.20", rdUK)
	stale.At = time.Now().Add(-time.Hour)
	w.putBox(t, stale)
	w.requireRegionalStates(t, "uk's box stale", "", reasonNoServingBox)
	reset()
	w.requireRegionalStates(t, "reset", "", "")

	// Incomplete evidence: every region, whatever its boxes say.
	dora := rdBox("dora", "uk", "203.0.113.22")
	dora.NoEdges = true // a fresh heartbeat with no edges file
	w.putBox(t, dora)
	w.requireRegionalStates(t, "a fresh box with no edges file", reasonEvidenceIncomplete, reasonEvidenceIncomplete)
	dora.At = time.Now().Add(-time.Hour)
	w.putBox(t, dora)
	w.requireRegionalStates(t, "that box retired", "", "")
	unread := rdBox("betty", "uk", "203.0.113.20", rdUK)
	unread.AliasesRead = false
	w.putBox(t, unread)
	w.requireRegionalStates(t, "aliases_read false", reasonEvidenceIncomplete, reasonEvidenceIncomplete)
	// A heartbeat from a binary that predates the field: no key at all.
	hb, err := json.Marshal(map[string]any{"generated_at": time.Now().UTC(), "label": "betty", "region": "eu-west-1",
		"metrics": map[string]any{"release": rdFloor()}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(hb), "aliases_read") {
		t.Fatalf("fixture heartbeat carries the key: %s", hb)
	}
	putFixtureObject(t, w.fx.rel, "status/boxes/betty.json", hb)
	w.requireRegionalStates(t, "no aliases_read key", reasonEvidenceIncomplete, reasonEvidenceIncomplete)
	bare := rdBox("betty", "uk", "203.0.113.20", rdUK)
	bare.NoMetrics = true
	w.putBox(t, bare)
	w.requireRegionalStates(t, "no metrics", reasonEvidenceIncomplete, reasonEvidenceIncomplete)
	reset()

	// A real route at the name, or at "*."+name: route-collision.
	for _, key := range []string{rdHost, "*." + rdHost} {
		b := rdBox("annie", "", "203.0.113.10", rdIE)
		b.Hosts[key] = edgesfile.Host{Role: edgesfile.RoleHome}
		w.putBox(t, b)
		w.requireRegionalStates(t, "a real route at "+key, reasonRouteCollision, reasonRouteCollision)
	}
	reset()

	// Settling: a fresh box that has not reported since the claim was
	// created; one that lists the name, or "*."+name, as an alias row; a
	// file publishing either as an alias.
	before := rdBox("betty", "uk", "203.0.113.20", rdUK)
	before.At = time.Now().Add(-2 * time.Minute)
	w.putBox(t, before)
	w.requireRegionalStates(t, "betty reported before created_at", reasonSettling, reasonSettling)
	reset()
	for _, key := range []string{rdHost, "*." + rdHost} {
		b := rdBox("betty", "uk", "203.0.113.20", rdUK)
		b.Aliases = map[string]status.AliasReading{key: {Route: rdUK}}
		w.putBox(t, b)
		w.requireRegionalStates(t, "betty lists "+key+" as an alias row", reasonSettling, reasonSettling)
		reset()
		a := rdBox("annie", "", "203.0.113.10", rdIE)
		a.Hosts[key] = edgesfile.Host{Role: edgesfile.RoleHome, Alias: true}
		w.putBox(t, a)
		w.requireRegionalStates(t, "annie publishes "+key+" as an alias", reasonSettling, reasonSettling)
		reset()
	}

	// First match wins: incomplete evidence over a collision, a collision
	// over settling.
	b := rdBox("annie", "", "203.0.113.10", rdIE)
	b.Hosts[rdHost] = edgesfile.Host{Role: edgesfile.RoleHome}
	w.putBox(t, b)
	w.putBox(t, before)
	w.requireRegionalStates(t, "a collision while settling", reasonRouteCollision, reasonRouteCollision)
	w.putBox(t, unread)
	w.requireRegionalStates(t, "a collision with incomplete evidence", reasonEvidenceIncomplete, reasonEvidenceIncomplete)
}

// TestPlacementsGetShowsADeletedTarget (Review Focus 1): once uk's box no
// longer publishes its target (the instance was deleted or moved), uk is
// not ready, and ie, whose instance still serves, stays ready.
func TestPlacementsGetShowsADeletedTarget(t *testing.T) {
	w := newRegionalWorld(t, "code-rdget-deleted")
	w.putRegionalWorldClaim(t, time.Now().Add(-time.Minute))
	w.requireRegionalStates(t, "both serving", "", "")
	w.putBox(t, rdBox("betty", "uk", "203.0.113.20"))
	entries := w.requireRegionalStates(t, "uk's route gone", "", reasonNoServingBox)
	if len(entries[1].Boxes) != 0 {
		t.Fatalf("uk boxes = %+v, want none", entries[1].Boxes)
	}
}

// The PUT answers the regional view it built from its own snapshot: right
// after creation every box reported before created_at, so every region is
// settling.
func TestPlacementsPutAnswersTheRegionalView(t *testing.T) {
	w := newRegionalWorld(t, "code-rdput-view")
	for _, b := range []regionalBox{rdBox("annie", "", "203.0.113.10", rdIE), rdBox("betty", "uk", "203.0.113.20", rdUK)} {
		b.At = time.Now().Add(-time.Minute)
		w.putBox(t, b)
	}
	code, out := w.put(t, rdHost, rdBoth())
	if code != http.StatusOK {
		t.Fatalf("PUT = %d %s", code, out)
	}
	var got placementsResp
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got.Mode != "regional" || len(got.Placements) != 2 {
		t.Fatalf("answer = %s, want the regional view", out)
	}
	for _, p := range got.Placements {
		if p.Ready || p.Reason != reasonSettling {
			t.Errorf("%s = ready %v reason %q, want settling", p.Region, p.Ready, p.Reason)
		}
	}
}

// A regional domain is never given the single-edge DNS advice (one set of
// edge addresses for every region): the list row, the per-host GET and the
// settings page point at the placements read instead, and send no records.
// An ordinary claim beside it keeps its advice.
func TestRegionalDomainGetsNoSingleEdgeDNSAdvice(t *testing.T) {
	w := newRegionalWorld(t, "code-rd-dnsadvice")
	w.putRegionalWorldClaim(t, time.Now())
	attachShopClaim(t, w.fx, w.fx.sqid, "shop", "plain.example.com", rdIE)
	want := regionalDNSGuidance(rdHost)

	status, out := getJSON(t, domainsURL(w.fx, w.fx.sqid, "shop"), w.token)
	if status != http.StatusOK {
		t.Fatalf("list = %d %v", status, out)
	}
	rows := map[string]map[string]any{}
	for _, r := range out["domains"].([]any) {
		row := r.(map[string]any)
		rows[row["host"].(string)] = row
	}
	status, got := getJSON(t, domainGetURL(w.fx, w.fx.sqid, "shop", rdHost), w.token)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d %v", rdHost, status, got)
	}
	for what, row := range map[string]map[string]any{"list": rows[rdHost], "GET": got["domain"].(map[string]any)} {
		if row == nil || row["guidance"] != want || row["records"] != nil {
			t.Errorf("%s row = %v, want guidance %q and no records", what, row, want)
		}
		// Not "checking" forever (whole-branch R1 P2-2): no box ever
		// reports a regional apex, so its state says where readiness is.
		if row["state"] != StateRegional || row["reason"] != "per-region" || row["detail"] != regionalStateDetail {
			t.Errorf("%s row = %v, want state %q, reason per-region, detail %q", what, row, StateRegional, regionalStateDetail)
		}
	}
	if plain := rows["plain.example.com"]; plain == nil || plain["guidance"] == want || plain["records"] == nil {
		t.Errorf("ordinary row = %v, want its own DNS advice and records", plain)
	}

	acct, err := w.fx.st.AccountBySqid(w.fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account %s: %v", w.fx.sqid, err)
	}
	views := map[string]DomainView{}
	for _, dv := range w.fx.srv.settingsDomains(context.Background(), acct, "shop", nil) {
		views[dv.Domain] = dv
	}
	if dv := views[rdHost]; dv.Guidance != want || dv.State != StateRegional || dv.Detail != regionalStateDetail {
		t.Errorf("settings row = %+v, want guidance %q, state %q, detail %q", dv, want, StateRegional, regionalStateDetail)
	}
	if dv := views["plain.example.com"]; dv.Guidance == "" || dv.Guidance == want {
		t.Errorf("ordinary settings row = %+v, want its own DNS advice", dv)
	}
}

// A regional wildcard keeps the one record its certificate needs
// (whole-branch R1 P2-3): with the delegation missing, the list row and the
// per-host GET say "missing" AND carry the _acme-challenge CNAME to create,
// required, while still sending none of the single-edge pointing records.
func TestRegionalWildcardKeepsTheDelegationRecord(t *testing.T) {
	const zone = "acme.example.org"
	w := newRegionalWorld(t, "code-rd-delegation")
	w.fx.srv.delegationZone = zone
	w.fx.srv.lookupCNAME = func(_ context.Context, name string) (string, error) {
		return name + "." + zone + ".", nil
	}
	both := rdBoth()
	both.Wildcard = boolp(true)
	w.mustPut(t, rdHost, both)
	// The delegation is removed after creation.
	w.fx.srv.lookupCNAME = func(context.Context, string) (string, error) { return "", errors.New("not found") }

	status, out := getJSON(t, domainsURL(w.fx, w.fx.sqid, "shop"), w.token)
	if status != http.StatusOK {
		t.Fatalf("list = %d %v", status, out)
	}
	var listed map[string]any
	for _, r := range out["domains"].([]any) {
		if row := r.(map[string]any); row["host"] == rdHost {
			listed = row
		}
	}
	status, got := getJSON(t, domainGetURL(w.fx, w.fx.sqid, "shop", rdHost), w.token)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d %v", rdHost, status, got)
	}
	for what, row := range map[string]map[string]any{"list": listed, "GET": got["domain"].(map[string]any)} {
		if row == nil || row["delegation_status"] != "missing" || row["state"] != StateRegional {
			t.Fatalf("%s row = %v, want delegation missing and state %q", what, row, StateRegional)
		}
		recs, _ := row["records"].([]any)
		if len(recs) != 1 {
			t.Fatalf("%s records = %v, want only the delegation CNAME", what, row["records"])
		}
		rec := recs[0].(map[string]any)
		if rec["type"] != "CNAME" || rec["name"] != "_acme-challenge."+rdHost ||
			rec["value"] != "_acme-challenge."+rdHost+"."+zone || rec["required"] != true || rec["set"] != "acme" {
			t.Fatalf("%s record = %v, want the required _acme-challenge CNAME into %s", what, rec, zone)
		}
	}
}
