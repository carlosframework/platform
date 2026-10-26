package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbreads"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

func decode(t *testing.T, body string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(body), v); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
}

func TestInstanceDoorsCarryLabels(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	publishRegionEdges(t, tb)
	if _, err := provision.SetRecordMove(context.Background(), tb.fx.rel, tb.sqid, "shop", remoteHost,
		provision.OfflineStart(labelMoveID, "uk", "au", "ops@example.com", time.Now())); err != nil {
		t.Fatal(err)
	}
	status, _, body := rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop"), tb.token, "")
	var list struct {
		Instances []struct {
			Host, Region string
			RegionName   string `json:"region_name"`
			MovePhrase   string `json:"move_phrase"`
		} `json:"instances"`
	}
	decode(t, body, &list)
	got := map[string][3]string{}
	for _, r := range list.Instances {
		got[r.Host] = [3]string{r.Region, r.RegionName, r.MovePhrase}
	}
	if status != http.StatusOK || got[remoteHost] != [3]string{"uk", "London (UK)", "moving to Sydney (AU)"} ||
		got[localHost] != [3]string{"ie", "Dublin (IE)", ""} {
		t.Fatalf("list = %d %v", status, got)
	}
	status, _, body = rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop")+"/"+remoteHost, tb.token, "")
	var one struct {
		RegionName string `json:"region_name"`
		MovePhrase string `json:"move_phrase"`
	}
	decode(t, body, &one)
	if status != http.StatusOK || one.RegionName != "London (UK)" || one.MovePhrase != "moving to Sydney (AU)" {
		t.Fatalf("get = %d %+v", status, one)
	}

	// The create door: region_name is still placeOf's (from eligible boxes
	// only, so here the bare code: the fixture has no secrets key), and
	// region_label is the name map's.
	status, _, body = rawReq(t, http.MethodPost, instancesURL(tb.fx, tb.sqid, "shop"), tb.token,
		`{"host":"uk2.shop.example.com","region":"uk"}`)
	var created struct {
		RegionName  string `json:"region_name"`
		RegionLabel string `json:"region_label"`
	}
	decode(t, body, &created)
	if status != http.StatusCreated || created.RegionName == "" || created.RegionLabel != "London (UK)" {
		t.Fatalf("create = %d %s", status, body)
	}
}

func TestAppDoorsCarryLabels(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	publishRegionEdges(t, tb)

	// /regions: a label per entry, and app_default's.
	_, res := getJSON(t, tb.fx.ts.URL+"/api/cli/apps/"+tb.sqid+"/shop/regions", tb.token)
	d, _ := res["app_default"].(map[string]any)
	if d["label"] != "Dublin (IE)" || d["region"] != "ie" {
		t.Fatalf("app_default = %v", d)
	}
	labels := map[string]any{}
	for _, e := range res["regions"].([]any) {
		m := e.(map[string]any)
		labels[m["code"].(string)] = m["label"]
	}
	if labels["ie"] != "Dublin (IE)" || labels["uk"] != "London (UK)" {
		t.Fatalf("regions = %v", labels)
	}

	// /new: region_label beside region_name.
	_, created := postJSON(t, newAppURL(tb.fx), map[string]string{"name": "cart"}, tb.token)
	if created["region_label"] != "Dublin (IE)" {
		t.Fatalf("/new = %v", created)
	}

	// routes: the console box's row for the ie instance.
	_, rres := getJSON(t, tb.fx.ts.URL+"/api/cli/apps/"+tb.sqid+"/shop/routes", tb.token)
	found := false
	for _, e := range rres["routes"].([]any) {
		m := e.(map[string]any)
		if m["host"] == localHost {
			found = m["region"] == "ie" && m["region_name"] == "Dublin (IE)"
		}
	}
	if !found {
		t.Fatalf("routes = %v", rres)
	}
}

// TestAppListCarriesStoredRegions: §4's /list, labels 3 and R3-3: SQLite
// and one registry listing, whatever the number of apps; no store call.
func TestAppListCarriesStoredRegions(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	now := time.Now()
	for _, app := range []string{"blog", "legacy"} {
		if _, err := tb.fx.st.CreateAppIn(5151, app, "paul@keymail.dev", now); err != nil {
			t.Fatal(err)
		}
	}
	regA, _ := registry.Open(tb.fx.regPath)
	if err := regA.Upsert(registry.Route{Host: "legacy.shop.example.com", Kind: "instance", App: "legacy",
		Account: tb.sqid, Region: "fleet/private"}); err != nil {
		t.Fatal(err)
	}
	publishRegionEdges(t, tb)
	cs := &opCountStore{Store: tb.fx.rel} // Task 4: every Store method counted
	tb.fx.srv.cfg.Releases = cs
	lists := 0
	tb.fx.srv.listRoutes = func() ([]registry.Route, error) { lists++; return regA.List() }
	listApps := func() map[string]map[string]any {
		status, _, body := rawReq(t, http.MethodGet, tb.fx.ts.URL+"/api/cli/apps/"+tb.sqid+"/list", tb.token, "")
		var rows []map[string]any
		decode(t, body, &rows)
		if status != http.StatusOK {
			t.Fatalf("/list = %d %s", status, body)
		}
		out := map[string]map[string]any{}
		for _, r := range rows {
			out[r["app"].(string)] = r
		}
		return out
	}
	cs.reset()
	rows := listApps()
	if rows["shop"]["region_name"] != "Dublin (IE)" || rows["shop"]["region"] != "ie" ||
		rows["legacy"]["region_name"] != "fleet private" || rows["legacy"]["region"] != "fleet/private" {
		t.Fatalf("/list = %v", rows)
	}
	if _, has := rows["shop"]["elsewhere"]; has {
		t.Fatal("/list carries no elsewhere counts (labels 3)")
	}
	if lists != 1 {
		t.Fatalf("/list listed the registry %d times for 3 apps, want once", lists)
	}
	if n := cs.total(); n != 0 {
		t.Fatalf("/list made %d store calls %v, want none: SQLite and the registry only", n, cs.snapshot())
	}
	// An unreadable registry: legacy's fleet is unknown, so no region and an
	// empty name (a dash in the CLI), never the home.
	tb.fx.srv.listRoutes = func() ([]registry.Route, error) { return nil, errors.New("registry unreadable") }
	rows = listApps()
	if _, has := rows["legacy"]["region"]; has || rows["legacy"]["region_name"] != "" {
		t.Fatalf("unreadable registry: legacy = %v", rows["legacy"])
	}
	// §10's GET /api/cli/apps check is Task 4's TestPlainAppListIsUnchanged,
	// against the base's bytes.
}

// TestFleetCreateCarriesItsLabel (spec §4; Astra plan finding 3): a
// fleet-placed app's create answer has no region_name (the fleet is not a
// platform place) but does carry region_label, "fleet <name>".
func TestFleetCreateCarriesItsLabel(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	publishRegionEdges(t, tb)
	ctx := context.Background()
	if _, err := tb.fx.st.CreateAppIn(5151, "cart", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(ctx, tb.fx.rel, tb.sqid, "cart",
		provision.Manifest{Schema: 1, App: "cart", Domain: "cart.example.com", Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	if err := tb.fx.st.SetAppPlacement(5151, "cart", "fleet/private"); err != nil {
		t.Fatal(err)
	}
	code, _, body := rawReq(t, http.MethodPost, instancesURL(tb.fx, tb.sqid, "cart"), tb.token, `{"host":"a.cart.example.com"}`)
	var created struct {
		Region      string `json:"region"`
		RegionName  string `json:"region_name"`
		RegionLabel string `json:"region_label"`
	}
	decode(t, body, &created)
	if code != http.StatusCreated || created.Region != "fleet/private" || created.RegionName != "" || created.RegionLabel != "fleet private" {
		t.Fatalf("fleet create = %d %s", code, body)
	}
}

func TestSidecarListCarriesLabels(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	publishRegionEdges(t, tb)
	if err := provision.PutSidecarManifest(context.Background(), tb.fx.rel, tb.sqid, "shop", provision.SidecarManifest{
		Schema: 1, App: "shop", Pool: "shop", Channel: "stable", Regions: []string{"uk"}, Args: []string{"worker"}}); err != nil {
		t.Fatal(err)
	}
	u := sidecarsURL(tb.fx, tb.sqid, "shop")
	if status, _, out := rawReq(t, http.MethodPost, u, tb.token, `{"name":"bot","region":"uk"}`); status != http.StatusCreated {
		t.Fatalf("create = %d %s", status, out)
	}
	_, _, body := rawReq(t, http.MethodGet, u, tb.token, "")
	var list struct {
		Sidecars []struct {
			RegionName string `json:"region_name"`
		} `json:"sidecars"`
	}
	decode(t, body, &list)
	if len(list.Sidecars) != 1 || list.Sidecars[0].RegionName != "London (UK)" {
		t.Fatalf("sidecars = %s", body)
	}
}

// labelMoveFixture is a console whose shop app has one non-pooled,
// hibernating instance in uk (the move doors refuse a pooled or fleet
// record, moveGate), the uk and au boxes published with fresh status
// snapshots (the offline doors read both as complete evidence), the name map
// read, an operator's CLI token, and an offline move uk -> au on the record.
// It returns the fixture, the token and the instance's move URL.
func labelMoveFixture(t *testing.T) (*consoleFixture, string, string) {
	t.Helper()
	fx := newConsoleFixture(t)
	ctx := context.Background()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(ctx, fx.rel, release.OpsAccount, "shop",
		provision.Manifest{Schema: 1, App: "shop", Domain: "shop.example.com", Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	const host = "mv.shop.example.com"
	putShopRecord(t, fx, provision.Record{Schema: 1, Host: host, Slug: "mv", Region: "uk", Channel: "stable", CreatedAt: time.Now().UTC()})
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-labels-move")
	for _, b := range []struct{ box, placement, aws string }{{"box-uk", "uk", "eu-west-2"}, {"box-au", "au", "ap-southeast-2"}} {
		putRegionEdges(t, fx.rel, b.box, b.placement, b.aws)
		if err := status.WriteBox(ctx, fx.rel, status.Box{Label: b.box, GeneratedAt: time.Now(), Metrics: &status.BoxMetrics{}}); err != nil {
			t.Fatal(err)
		}
	}
	if !fx.srv.refreshRegionNames(ctx, nil, time.Now()) {
		t.Fatal("the region names were not read")
	}
	if _, err := provision.SetRecordMove(ctx, fx.rel, release.OpsAccount, "shop", host,
		provision.OfflineStart(labelMoveID, "uk", "au", "ops@example.com", time.Now())); err != nil {
		t.Fatal(err)
	}
	return fx, token, instancesURL(fx, release.OpsAccount, "shop") + "/" + host + "/move"
}

// TestMoveViewsCarryLabels (spec §4, labels 6): the Phase 1 view (its door
// needs CARLOS_MOVES_PHASE1) and the offline view (its doors refuse while
// Phase 1 is on) each carry the labels beside the codes, and the console's
// own waiting sentence names the source by its label (Astra plan finding 4).
func TestMoveViewsCarryLabels(t *testing.T) {
	fx, token, base := labelMoveFixture(t)
	t.Run("phase 1", func(t *testing.T) {
		fx.srv.cfg.MovesEnabled = true
		defer func() { fx.srv.cfg.MovesEnabled = false }()
		code, flat := getJSON(t, base, token)
		if code != http.StatusOK || flat["target"] != "au" || flat["target_name"] != "Sydney (AU)" {
			t.Fatalf("flat = %d %v", code, flat)
		}
		code, det := getJSON(t, base+"?detail=1", token)
		d, _ := det["detail"].(map[string]any)
		if code != http.StatusOK || d["from"] != "uk" || d["from_name"] != "London (UK)" || d["to_name"] != "Sydney (AU)" {
			t.Fatalf("detail = %d %v", code, det)
		}
	})
	t.Run("offline", func(t *testing.T) {
		code, off := getJSON(t, base+"/offline", token)
		if code != http.StatusOK || off["from"] != "uk" || off["to"] != "au" ||
			off["from_name"] != "London (UK)" || off["to_name"] != "Sydney (AU)" {
			t.Fatalf("offline = %d %v", code, off)
		}
		// Stopping waits for the seal: the sentence names the source region,
		// whichever check it stops at ("no eligible box in <from> ..." or
		// "Waiting for <box> in <from> ..."), by its label.
		w, _ := off["waiting"].(string)
		if !strings.Contains(w, "London (UK)") || strings.Contains(w, " in uk ") {
			t.Fatalf("waiting = %q, want the source's label", w)
		}
	})
}

func TestDBDoorsCarryLabels(t *testing.T) {
	fx := newDBFFixture(t, true)
	// The uk box as it publishes itself, with its AWS region.
	putFixtureObject(t, fx.rel, "control/edges/uk-1.json", []byte(
		`{"v":1,"box":"uk-1","eip":"203.0.113.10","region":"eu-west-2","placement":"uk","capabilities":["`+dbreads.Capability+`"],"hosts":{}}`))
	fx.srv.refreshRegionNames(context.Background(), nil, time.Now())

	status, _, body := rawReq(t, http.MethodGet, fx.listURL(), fx.member, "")
	var marker dbdoor.ForwardBody
	decode(t, body, &marker)
	if status != http.StatusConflict || marker.Region != "uk" || marker.RegionName != "London (UK)" ||
		marker.Error != fmt.Sprintf(dbfUpdateCarlos, dbfHost, "uk") {
		t.Fatalf("marker = %d %s", status, body)
	}

	putShopRecord(t, fx.consoleFixture, provision.Record{Host: "moving.example.com", Region: "uk", CreatedAt: time.Now().UTC(),
		Move: &provision.MoveState{ID: "mv_x", From: "uk", To: "ie", State: provision.MovePreparing}})
	good, _ := queryBody(t, "SELECT 1")
	res := fx.openRead(t, "moving.example.com", fx.member, good)
	raw, _ := io.ReadAll(res.Body)
	var refusal map[string]string
	decode(t, string(raw), &refusal)
	if res.StatusCode != http.StatusConflict || refusal["error"] != fmt.Sprintf(dbfMoving, "moving.example.com") ||
		refusal["from_name"] != "London (UK)" || refusal["to_name"] != "ie" {
		t.Fatalf("moving refusal = %d %v", res.StatusCode, refusal)
	}
	// A legacy journal (no id) names no endpoints.
	putShopRecord(t, fx.consoleFixture, provision.Record{Host: "legacy.example.com", Region: "uk", CreatedAt: time.Now().UTC(),
		Move: &provision.MoveState{To: "ie", State: provision.MovePreparing}})
	res = fx.openRead(t, "legacy.example.com", fx.member, good)
	raw, _ = io.ReadAll(res.Body)
	refusal = map[string]string{}
	decode(t, string(raw), &refusal)
	if _, has := refusal["from_name"]; has {
		t.Fatalf("a legacy move named its endpoints: %v", refusal)
	}
}

func TestStatusDoorsCarryLabels(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	publishRegionEdges(t, tb)
	if err := tb.fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	// box B's layout report, as its status tick writes it.
	b := status.CollectBox(nil, status.Probes{MachineID: "box-b", Region: "uk", Layout: &status.LayoutReport{
		Mode: "flat", Rows: map[string]status.RowLayout{remoteHost: {Layout: "flat"}}}}, time.Now())
	if err := status.WriteBox(context.Background(), tb.fx.rel, b); err != nil {
		t.Fatal(err)
	}
	_, inst := getJSON(t, tb.fx.ts.URL+"/api/cli/status/instances", tb.token)
	ok := false
	for _, e := range inst["instances"].([]any) {
		m := e.(map[string]any)
		if m["box"] == status.Label("box-b") {
			ok = m["region"] == "uk" && m["region_name"] == "London (UK)"
		}
	}
	if !ok {
		t.Fatalf("status instances = %v", inst)
	}
	_, lay := getJSON(t, tb.fx.ts.URL+"/api/cli/status/layout", tb.token)
	ok = false
	for _, e := range lay["boxes"].([]any) {
		m := e.(map[string]any)
		if m["box"] == status.Label("box-b") {
			ok = m["region"] == "uk" && m["region_name"] == "London (UK)"
		}
	}
	if !ok {
		t.Fatalf("status layout = %v", lay)
	}
}

// TestSeededAndImportedCreatesCarryLabels (Astra branch review, round 1,
// P2): the --from and import create doors answer region_label as the
// ordinary create does.
func TestSeededAndImportedCreatesCarryLabels(t *testing.T) {
	check := func(name string, f fromFixture, code int, out map[string]any, wantCode int) {
		t.Helper()
		want := regionlabel.ForCode("", f.fx.srv.regionHome(), f.fx.srv.regionNames()).Text
		if code != wantCode || want == "" || out["region_label"] != want {
			t.Fatalf("%s = %d, region_label %v, want %q: %v", name, code, out["region_label"], want, out)
		}
	}
	f := newFromFixture(t, 30)
	f.fx.srv.refreshRegionNames(context.Background(), nil, time.Now())
	code, out := f.createAs(t, f.token, `{"host":"canary.shop.example.com","from":{"host":"main.shop.example.com"}}`)
	f.fx.srv.seedCopies.Wait()
	check("from", f, code, out, http.StatusAccepted)

	imp := newImportFixture(t)
	imp.fx.srv.refreshRegionNames(context.Background(), nil, time.Now())
	code, out = beginImport(t, imp, importHost, importSHA, 4096)
	check("import", imp, code, out, http.StatusCreated)
}
