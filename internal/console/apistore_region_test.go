package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/storecfg"
)

// Regional stores at the console's doors (objstore/region.go): create and
// grant take a region, the reply says where a store is and which regions
// the deployment makes stores in, and scanning refuses a store outside the
// scanner's region.

// regionArmed is storeArmed with a second region, eu-west-2, and an app of
// its own, shop, with nothing declared.
func regionArmed(t *testing.T, code string) (*consoleFixture, *objstore.MemProvisioner, *objstore.MemProvisioner, string) {
	t.Helper()
	fx, home, token, _ := storeArmed(t, code)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	return fx, home, home.AddRegion("eu-west-2"), token
}

func regionRecord(t *testing.T, fx *consoleFixture, env string) *objstore.Record {
	t.Helper()
	rec, _, err := objstore.GetIn(context.Background(), fx.rel, release.OpsAccount, "shop", env)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// The grant door makes the bucket in the region it names and delivers that
// region; the reply and the audit row say where.
func TestAPIStoreGrantInAnotherRegion(t *testing.T) {
	fx, home, uk, token := regionArmed(t, "code-store-region-grant")
	url := storeEnvURL(fx, "shop", "uk")
	if s, o := postJSON(t, url, map[string]any{"env_prefix": "SHOP_S3", "region": "eu-west-2", "unscanned": true}, token); s != http.StatusOK {
		t.Fatalf("declare = %d %v", s, o)
	}
	grantURL := storeURL(fx, "shop") + "/grant?environment=uk"
	status, out := postJSON(t, grantURL, map[string]any{"region": "eu-west-2", "unscanned": true}, token)
	if status != http.StatusOK {
		t.Fatalf("grant = %d %v", status, out)
	}
	if prov := block(t, out, "provisioned"); prov["region"] != "eu-west-2" || prov["bucket"] != "carlos-bab-shop-uk" {
		t.Fatalf("provisioned = %v", prov)
	}
	if out["region"] != "eu-west-2" {
		t.Fatalf("reply region = %v", out["region"])
	}
	if got := strList(t, out, "store_regions"); len(got) != 2 || got[0] != "eu-west-1" || got[1] != "eu-west-2" {
		t.Fatalf("store_regions = %v", got)
	}
	if _, ok := uk.Buckets["carlos-bab-shop-uk"]; !ok || len(home.Buckets) != 0 {
		t.Fatalf("buckets: eu-west-2 %v, home %v", uk.Buckets, home.Buckets)
	}
	rec := regionRecord(t, fx, "uk")
	if rec.Grant.Region != "eu-west-2" {
		t.Fatalf("grant block region = %q", rec.Grant.Region)
	}
	m, err := loadEnvVars(fx, "shop", "uk")
	if err != nil {
		t.Fatal(err)
	}
	if v := m["SHOP_S3_REGION"]; v.Kind != "env" || v.Value != "eu-west-2" {
		t.Fatalf("SHOP_S3_REGION = %+v", v)
	}
	auditedBy(t, fx, "shop", "store-grant", strings.ToLower(fx.srv.cfg.StoreOperators[0]), "in region eu-west-2 in environment uk")

	// A re-run naming another region is refused, and changes nothing.
	status, out = postJSON(t, grantURL, map[string]any{"region": "eu-west-1"}, token)
	if status != http.StatusConflict || !strings.Contains(out["error"].(string), "region is fixed") {
		t.Fatalf("re-grant in another region = %d %v, want 409", status, out)
	}
	if len(home.Buckets) != 0 {
		t.Fatalf("a refused re-grant made a bucket at home: %v", home.Buckets)
	}
}

// A region the deployment does not place new stores in is refused at the
// create door before anything is read or written, and the refusal lists
// the regions it does place stores in. The grant door refuses a malformed
// region the same way; a first grant of a declaration naming an unlisted
// region is refused by the walk with nothing made.
func TestAPIStoreRefusesAnUnconfiguredRegion(t *testing.T) {
	fx, home, uk, token := regionArmed(t, "code-store-region-unknown")
	status, out := postJSON(t, storeURL(fx, "shop"), map[string]any{"region": "ap-south-1"}, token)
	if status != http.StatusBadRequest || !strings.Contains(out["error"].(string), "eu-west-1, eu-west-2") {
		t.Fatalf("create with an unconfigured region = %d %v, want 400 listing the regions", status, out)
	}
	for _, door := range []string{"", "/grant"} {
		status, _ = postJSON(t, storeURL(fx, "shop")+door, map[string]any{"region": "eu west 2"}, token)
		if status != http.StatusBadRequest {
			t.Fatalf("door %q with a malformed region = %d, want 400", door, status)
		}
	}
	if regionRecord(t, fx, "") != nil {
		t.Fatal("a refused create wrote a record")
	}
	if s, o := postJSON(t, storeURL(fx, "shop"), map[string]any{}, token); s != http.StatusOK {
		t.Fatalf("declare = %d %v", s, o)
	}
	rewriteRecord(t, fx, func(rec *objstore.Record) { rec.Declared.Region = "ap-south-1" })
	status, out = postJSON(t, storeURL(fx, "shop")+"/grant", map[string]any{"region": "ap-south-1", "unscanned": true}, token)
	if status != http.StatusConflict || out["error"] != "this store's region is not one this console makes stores in (it makes them in eu-west-1, eu-west-2). nothing was created" {
		t.Fatalf("first grant in an unlisted region = %d %v, want 409", status, out)
	}
	if rec := regionRecord(t, fx, ""); rec.Grant != nil {
		t.Fatalf("a refused grant wrote its block: %+v", rec.Grant)
	}
	untouched(t, home, "a refused region")
	untouched(t, uk, "a refused region")
}

// The create door records the member's region and refuses moving it once
// the store is granted. Every later call names it: a re-run of create or a
// grant naming none, or another, is refused with nothing written.
func TestAPIStoreCreateDeclaresARegion(t *testing.T) {
	fx, home, uk, token := regionArmed(t, "code-store-region-create")
	url := storeURL(fx, "shop")
	status, out := postJSON(t, url, map[string]any{"region": "eu-west-2", "unscanned": true}, token)
	if status != http.StatusOK || out["region"] != "eu-west-2" || block(t, out, "declared")["region"] != "eu-west-2" {
		t.Fatalf("create with a region = %d %v", status, out)
	}
	// Re-run naming its region: no change.
	if status, out := postJSON(t, url, map[string]any{"region": "eu-west-2", "unscanned": true}, token); status != http.StatusOK || out["region"] != "eu-west-2" {
		t.Fatalf("re-run create = %d %v", status, out)
	}
	// Re-declared in another region before any grant: allowed.
	if status, out := postJSON(t, url, map[string]any{"region": "eu-west-1"}, token); status != http.StatusOK || out["region"] != "eu-west-1" {
		t.Fatalf("re-declare = %d %v", status, out)
	}
	if status, out := postJSON(t, url, map[string]any{"region": "eu-west-2", "unscanned": true}, token); status != http.StatusOK {
		t.Fatalf("re-declare back = %d %v", status, out)
	}
	// An operator's grant cannot overrule the declared region.
	status, out = postJSON(t, url+"/grant", map[string]any{"region": "eu-west-1"}, token)
	if status != http.StatusConflict || out["error"] != "this store was declared in eu-west-2. run the command again with --region eu-west-2, or declare it again with carlos store create --region before it is granted" {
		t.Fatalf("grant against the declared region = %d %v, want 409", status, out)
	}
	untouched(t, home, "a grant refused for its region")
	untouched(t, uk, "a grant refused for its region")
	if s, o := postJSON(t, url+"/grant", map[string]any{"region": "eu-west-2", "unscanned": true}, token); s != http.StatusOK {
		t.Fatalf("grant = %d %v", s, o)
	}
	if _, ok := uk.Buckets["carlos-bab-shop"]; !ok {
		t.Fatalf("eu-west-2 buckets = %v", uk.Buckets)
	}
	// Once granted, the region is fixed at the create door too.
	status, out = postJSON(t, url, map[string]any{"region": "eu-west-1"}, token)
	if status != http.StatusConflict || !strings.Contains(out["error"].(string), "already granted in eu-west-2") {
		t.Fatalf("moving a granted store = %d %v, want 409", status, out)
	}
	if status, _ := postJSON(t, url, map[string]any{"region": "eu-west-2"}, token); status != http.StatusOK {
		t.Fatalf("create naming the store's own region = %d, want 200", status)
	}
	status, out = postJSON(t, url, map[string]any{}, token)
	if status != http.StatusConflict || out["error"] != storeRegionUnnamedMsg("eu-west-2") {
		t.Fatalf("create naming no region on a granted store = %d %v, want 409", status, out)
	}
}

// Invariant: a store's region is chosen once, at create, and every later
// call repeats it exactly; nothing is inherited. Each refusal below leaves
// no grant, no claim and no backend call.
func TestAPIStoreRegionMustBeNamedOnEveryCall(t *testing.T) {
	fx, home, uk, token := regionArmed(t, "code-store-region-named")
	url := storeURL(fx, "shop")
	nothing := func(when string) {
		t.Helper()
		if rec := regionRecord(t, fx, ""); rec != nil && (rec.Grant != nil || rec.Provisioned != nil) {
			t.Fatalf("%s granted: %+v", when, rec)
		}
		if keys, _ := fx.rel.List(context.Background(), "objstore/name-claims/"); len(keys) != 0 {
			t.Fatalf("%s left claims: %v", when, keys)
		}
		untouched(t, home, when)
		untouched(t, uk, when)
	}
	if s, o := postJSON(t, url, map[string]any{"region": "eu-west-2", "unscanned": true}, token); s != http.StatusOK {
		t.Fatalf("declare = %d %v", s, o)
	}
	before := regionRecord(t, fx, "")
	// create re-run naming none: refused, the declaration unchanged.
	status, out := postJSON(t, url, map[string]any{"unscanned": true}, token)
	if status != http.StatusConflict || out["error"] != storeRegionUnnamedMsg("eu-west-2") {
		t.Fatalf("create naming no region = %d %v, want 409", status, out)
	}
	if after := regionRecord(t, fx, ""); !after.Declared.At.Equal(before.Declared.At) || after.Declared.Region != "eu-west-2" {
		t.Fatalf("a refused create rewrote the declaration: %+v", after.Declared)
	}
	// grant naming none: refused.
	status, out = postJSON(t, url+"/grant", map[string]any{"unscanned": true}, token)
	if status != http.StatusConflict || out["error"] != storeRegionUnnamedMsg("eu-west-2") {
		t.Fatalf("grant naming no region = %d %v, want 409", status, out)
	}
	nothing("a grant naming no region")
	// provision naming none, on an approved account: refused.
	approveStoreAccount(t, fx, "op@example.com")
	status, out = postJSON(t, url+"/provision", map[string]any{"unscanned": true}, token)
	if status != http.StatusConflict || out["error"] != storeRegionUnnamedMsg("eu-west-2") {
		t.Fatalf("provision naming no region = %d %v, want 409", status, out)
	}
	nothing("a provision naming no region")

	// A home declaration binds as well (Round 2 finding C): a grant
	// elsewhere is refused.
	if s, o := postJSON(t, url, map[string]any{"region": "eu-west-1"}, token); s != http.StatusOK {
		t.Fatalf("re-declare at home = %d %v", s, o)
	}
	status, out = postJSON(t, url+"/grant", map[string]any{"region": "eu-west-2", "unscanned": true}, token)
	if status != http.StatusConflict || !strings.HasPrefix(out["error"].(string), "this store was declared in eu-west-1.") {
		t.Fatalf("foreign grant on a home declaration = %d %v, want 409", status, out)
	}
	nothing("a foreign grant on a home declaration")
}

// Invariant: a regional store's bucket is always minted. A grant naming a
// bucket for a store in another region is refused before any claim or
// backend call, before the scanning acknowledgement is even asked about.
func TestAPIStoreGrantRefusesRegionalAdoption(t *testing.T) {
	fx, home, uk, token := regionArmed(t, "code-store-region-adopt")
	url := storeURL(fx, "shop")
	if s, o := postJSON(t, url, map[string]any{"region": "eu-west-2", "unscanned": true}, token); s != http.StatusOK {
		t.Fatalf("declare = %d %v", s, o)
	}
	for _, body := range []map[string]any{
		{"region": "eu-west-2", "unscanned": true, "bucket": "shop-uploads-uk"},
		{"region": "eu-west-2", "bucket": "shop-uploads-uk"},
	} {
		status, out := postJSON(t, url+"/grant", body, token)
		if status != http.StatusConflict || out["error"] != storeRegionalAdoptionMsg {
			t.Fatalf("regional adoption %v = %d %v, want 409", body, status, out)
		}
	}
	if rec := regionRecord(t, fx, ""); rec.Grant != nil {
		t.Fatalf("a refused adoption wrote its grant: %+v", rec.Grant)
	}
	if keys, _ := fx.rel.List(context.Background(), "objstore/name-claims/"); len(keys) != 0 {
		t.Fatalf("a refused adoption left claims: %v", keys)
	}
	untouched(t, home, "a refused adoption")
	untouched(t, uk, "a refused adoption")
}

// Invariant: browser uploads and conversion refuse a store in another
// region before any S3 call, saying it is not supported yet: the console's
// bucket settings client reaches its own region only.
func TestUploadsRefuseAStoreInAnotherRegion(t *testing.T) {
	fx, _, _, token := regionArmed(t, "code-store-region-uploads")
	buckets := storecfg.NewFake()
	fx.srv.cfg.StoreConversion = true
	fx.srv.cfg.StoreBuckets = buckets
	fx.srv.cfg.StoreAccountID = mediaTestAccountID
	url := storeURL(fx, "shop")
	if s, o := postJSON(t, url, map[string]any{"region": "eu-west-2", "unscanned": true}, token); s != http.StatusOK {
		t.Fatalf("declare = %d %v", s, o)
	}
	if s, o := postJSON(t, url+"/grant", map[string]any{"region": "eu-west-2", "unscanned": true}, token); s != http.StatusOK {
		t.Fatalf("grant = %d %v", s, o)
	}
	want := mediaText("media.store_region", "eu-west-2")
	for _, c := range []struct{ method, body string }{
		{http.MethodGet, ""},
		{http.MethodPost, `{"enabled":true,"origins":["https://shop.example.com"]}`},
		{http.MethodPost, `{"enabled":false}`},
	} {
		status, _, raw := rawReq(t, c.method, url+"/uploads", token, c.body)
		var got struct{ Error, Code string }
		_ = json.Unmarshal([]byte(raw), &got)
		if status != http.StatusConflict || got.Code != mediaCodeStoreRegion || got.Error != want {
			t.Fatalf("%s uploads %s = %d %s, want 409 %s", c.method, c.body, status, raw, mediaCodeStoreRegion)
		}
	}
	// The shared check conversion and dispatch use answers the same.
	func() {
		defer fx.srv.storeWalks.lock(fx.sqid, "shop", "")()
		_, code, check, err := fx.srv.mediaStoreCheck(context.Background(), fx.sqid, "shop")
		if err != nil || code != mediaCodeStoreRegion || check != "eu-west-2" {
			t.Fatalf("mediaStoreCheck = %q %q %v, want %s", code, check, err, mediaCodeStoreRegion)
		}
	}()
	if len(buckets.Calls) != 0 {
		t.Fatalf("a regional store reached the settings client: %v", buckets.Calls)
	}
	if rec := regionRecord(t, fx, ""); rec.Conversion != nil {
		t.Fatalf("a refusal recorded a verification: %+v", rec.Conversion)
	}
}

// A console with no store backend still says it knows about regions, with
// an empty list, and refuses any region.
func TestAPIStoreRegionsWithNoBackend(t *testing.T) {
	fx, token := storeFixture(t, "code-store-region-nobackend")
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	status, body := postRaw(t, storeURL(fx, "shop"), map[string]any{}, token)
	if status != http.StatusOK {
		t.Fatalf("declare = %d %s", status, body)
	}
	if !strings.Contains(body, `"store_regions":[]`) {
		t.Fatalf("reply = %s, want an empty store_regions list", body)
	}
	status, out := postJSON(t, storeURL(fx, "shop"), map[string]any{"region": "eu-west-2"}, token)
	if status != http.StatusBadRequest || !strings.Contains(out["error"].(string), "makes no object stores") {
		t.Fatalf("a region with no backend = %d %v", status, out)
	}
}

// Scanning is refused for a store outside the scanner's region: the
// member's request, the operator's grant and the operator's sweep, before
// the engine is touched.
func TestAPIScanRefusesAStoreInAnotherRegion(t *testing.T) {
	fx, _, uk, token := regionArmed(t, "code-scan-region")
	sc := objstore.NewMemScanner()
	fx.srv.cfg.StoreScanner = sc
	enableDeploymentScanning(t, fx)
	if s, o := postJSON(t, storeURL(fx, "shop"), map[string]any{"region": "eu-west-2", "unscanned": true}, token); s != http.StatusOK {
		t.Fatalf("declare = %d %v", s, o)
	}
	if s, o := postJSON(t, storeURL(fx, "shop")+"/grant", map[string]any{"region": "eu-west-2", "unscanned": true}, token); s != http.StatusOK {
		t.Fatalf("grant = %d %v", s, o)
	}
	if _, ok := uk.Buckets["carlos-bab-shop"]; !ok {
		t.Fatal("fixture: no bucket in eu-west-2")
	}
	status, out := postJSON(t, scanURL(fx, "shop"), map[string]any{"encrypted": false}, token)
	if status != http.StatusConflict || out["error"] != scanForeignRegionMsg {
		t.Fatalf("scan request = %d %v, want 409", status, out)
	}
	if rec := regionRecord(t, fx, ""); rec.Scanning != nil {
		t.Fatalf("a refused request was recorded: %+v", rec.Scanning)
	}

	// A record that says scanning was requested anyway (a hand edit, or a
	// request recorded before the store moved) still gets no engine.
	rewriteRecord(t, fx, func(rec *objstore.Record) {
		rec.Scanning = &objstore.ScanBlock{Requested: &objstore.ScanRequested{At: time.Now().UTC(), By: "member@example.com"}}
	})
	status, out = postJSON(t, scanURL(fx, "shop")+"/grant", map[string]any{}, token)
	if status != http.StatusConflict || out["error"] != scanForeignRegionMsg {
		t.Fatalf("scan grant = %d %v, want 409", status, out)
	}
	if rec := regionRecord(t, fx, ""); rec.Scanning.Enabled != nil {
		t.Fatal("a refused grant enabled the engine")
	}
	status, out = postJSON(t, scanURL(fx, "shop")+"/sweep", map[string]any{}, token)
	if status != http.StatusConflict || out["error"] != scanForeignRegionMsg {
		t.Fatalf("scan sweep = %d %v, want 409", status, out)
	}

	// And the hourly pass steps over a record that claims an engine.
	rewriteRecord(t, fx, func(rec *objstore.Record) {
		rec.Scanning.Enabled = &objstore.ScanEnabled{Engine: "mem", At: time.Now().UTC(), By: "op@example.com"}
	})
	listed := false
	fx.srv.storeListerFor = func(context.Context, *objstore.Provisioned) (objstore.ObjectLister, error) {
		listed = true
		return nil, nil
	}
	if err := fx.srv.scanOneApp(context.Background(), release.OpsAccount, "shop", time.Minute, time.Hour); err != nil {
		t.Fatalf("scan pass: %v", err)
	}
	if listed {
		t.Fatal("the scan pass listed a store outside the scanner's region")
	}
}

// The versions door reads a regional store's bucket through its region.
func TestAPIStoreVersionsReachTheRegionalBucket(t *testing.T) {
	fx, home, uk, token := regionArmed(t, "code-store-region-versions")
	fx.srv.cfg.StoreDeployment.Versioning = true
	if s, o := postJSON(t, storeURL(fx, "shop"), map[string]any{"region": "eu-west-2", "unscanned": true, "versioning": map[string]any{}}, token); s != http.StatusOK {
		t.Fatalf("declare = %d %v", s, o)
	}
	if s, o := postJSON(t, storeURL(fx, "shop")+"/grant", map[string]any{"region": "eu-west-2", "unscanned": true}, token); s != http.StatusOK {
		t.Fatalf("grant = %d %v", s, o)
	}
	uk.PutObject("carlos-bab-shop", "a.txt", []byte("one"))
	status, out := getJSON(t, storeURL(fx, "shop")+"/versioning", token)
	if status != http.StatusOK || out["bucket"] != versioningBucketInPlace {
		t.Fatalf("versioning status = %d %v, want the regional bucket read in place", status, out)
	}
	status, out = getJSON(t, fx.ts.URL+"/api/cli/apps/bab/shop/store/versions?key=a.txt", token)
	if status != http.StatusOK {
		t.Fatalf("versions = %d %v", status, out)
	}
	if vs, _ := out["versions"].([]any); len(vs) != 1 {
		t.Fatalf("versions = %v, want the one version in eu-west-2", out["versions"])
	}
	if len(home.Versioning) != 0 {
		t.Fatalf("the home region was asked about versions: %v", home.Versioning)
	}
}

func loadEnvVars(fx *consoleFixture, app, env string) (map[string]appconfig.Var, error) {
	m, err := appconfig.LoadEnvironment(context.Background(), fx.rel, release.OpsAccount, app, env)
	if err != nil {
		return nil, err
	}
	return m.Vars, nil
}

// rewriteRecord edits shop's own store record in place.
func rewriteRecord(t *testing.T, fx *consoleFixture, edit func(*objstore.Record)) {
	t.Helper()
	rec, etag, err := objstore.Get(context.Background(), fx.rel, release.OpsAccount, "shop")
	if err != nil || rec == nil {
		t.Fatalf("read record: %v", err)
	}
	edit(rec)
	if _, err := objstore.Put(context.Background(), fx.rel, release.OpsAccount, "shop", rec, etag); err != nil {
		t.Fatalf("rewrite record: %v", err)
	}
}

// Invariant: a store that requires scanning never becomes an unscanned
// regional store. On a plan that requires its stores scanned, the create
// door refuses declaring one in another region; a declaration that got
// there anyway (racing the door, or a hand edit) is refused by the
// operator's grant, from the walk's own read of the record, and by the
// self-serve provision; and no bucket is made anywhere.
func TestSelfServeScanRequiredRefusesAnotherRegion(t *testing.T) {
	fx, fake, token := selfServeArmed(t, "code-selfserve-region")
	uk := fake.AddRegion("eu-west-2")
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	status, out := postJSON(t, storeURL(fx, "shop"), map[string]any{"region": "eu-west-2", "unscanned": true}, token)
	if status != http.StatusConflict || out["error"] != storeRegionScanRequiredMsg {
		t.Fatalf("declare in eu-west-2 on a scan-required plan = %d %v, want 409", status, out)
	}
	if s, o := postJSON(t, storeURL(fx, "shop"), map[string]any{}, token); s != http.StatusOK {
		t.Fatalf("declare at home = %d %v", s, o)
	}
	rewriteRecord(t, fx, func(rec *objstore.Record) { rec.Declared.Region = "eu-west-2" })
	status, out = postJSON(t, storeURL(fx, "shop")+"/grant", map[string]any{"region": "eu-west-2", "unscanned": true}, token)
	if status != http.StatusConflict || out["error"] != storeRegionScanRequiredMsg {
		t.Fatalf("operator grant = %d %v, want 409", status, out)
	}
	status, out = postJSON(t, storeProvisionURL(fx, "shop"), map[string]any{"region": "eu-west-2", "unscanned": true}, token)
	if status != http.StatusConflict || out["error"] != scanForeignRegionMsg {
		t.Fatalf("provision = %d %v, want 409", status, out)
	}
	if rec := regionRecord(t, fx, ""); rec.Grant != nil {
		t.Fatalf("a refused grant wrote a block: %+v", rec.Grant)
	}
	untouched(t, uk, "a scan-required grant in another region")
	if _, ok := fake.Buckets["carlos-bab-shop"]; ok {
		t.Fatal("a scan-required grant in another region made a bucket at home")
	}
}

// Invariant: a store that asked to be scanned never becomes an unscanned
// regional store. A member's scan request on a declaration still at home
// refuses moving it to another region at the create door, and a grant of a
// declaration moved there anyway.
func TestAPIStoreRegionRefusedWithAScanRequest(t *testing.T) {
	fx, home, uk, token := regionArmed(t, "code-store-region-scanrequest")
	fx.srv.cfg.StoreScanner = objstore.NewMemScanner()
	enableDeploymentScanning(t, fx)
	if s, o := postJSON(t, storeURL(fx, "shop"), map[string]any{}, token); s != http.StatusOK {
		t.Fatalf("declare = %d %v", s, o)
	}
	if s, o := postJSON(t, scanURL(fx, "shop"), map[string]any{"encrypted": false}, token); s != http.StatusOK {
		t.Fatalf("scan request = %d %v", s, o)
	}
	status, out := postJSON(t, storeURL(fx, "shop"), map[string]any{"region": "eu-west-2", "unscanned": true}, token)
	if status != http.StatusConflict || out["error"] != storeRegionScanningMsg {
		t.Fatalf("moving a store with a scan request = %d %v, want 409", status, out)
	}
	rewriteRecord(t, fx, func(rec *objstore.Record) { rec.Declared.Region = "eu-west-2" })
	status, out = postJSON(t, storeURL(fx, "shop")+"/grant", map[string]any{"region": "eu-west-2", "unscanned": true}, token)
	if status != http.StatusConflict || out["error"] != storeRegionScanningMsg {
		t.Fatalf("grant of a moved store with a scan request = %d %v, want 409", status, out)
	}
	untouched(t, home, "a grant refused for its scan request")
	untouched(t, uk, "a grant refused for its scan request")
}

// A store in another region is made only with the caller's acknowledgement
// that it is not virus scanned, at the create door and at the grant.
func TestAPIStoreRegionNeedsTheUnscannedAcknowledgement(t *testing.T) {
	fx, home, uk, token := regionArmed(t, "code-store-region-unscanned")
	url := storeURL(fx, "shop")
	status, out := postJSON(t, url, map[string]any{"region": "eu-west-2"}, token)
	if status != http.StatusConflict || out["error"] != storeRegionUnscannedMsg {
		t.Fatalf("declare without --unscanned = %d %v, want 409", status, out)
	}
	if regionRecord(t, fx, "") != nil {
		t.Fatal("a refused declaration wrote a record")
	}
	if s, o := postJSON(t, url, map[string]any{"region": "eu-west-2", "unscanned": true}, token); s != http.StatusOK {
		t.Fatalf("declare = %d %v", s, o)
	}
	status, out = postJSON(t, url+"/grant", map[string]any{"region": "eu-west-2"}, token)
	if status != http.StatusConflict || out["error"] != storeRegionUnscannedMsg {
		t.Fatalf("grant without --unscanned = %d %v, want 409", status, out)
	}
	untouched(t, home, "a grant without the acknowledgement")
	untouched(t, uk, "a grant without the acknowledgement")
	// The deployment's own region needs nothing of the kind.
	if s, o := postJSON(t, storeEnvURL(fx, "shop", "home"), map[string]any{"region": "eu-west-1"}, token); s != http.StatusOK {
		t.Fatalf("declare naming the home region = %d %v", s, o)
	}
	if rec := regionRecord(t, fx, "home"); rec.Declared.Region != "" {
		t.Fatalf("the home region was recorded as %q, want none", rec.Declared.Region)
	}
}

// Invariant: an explicitly requested location or bucket fails closed. A
// null, empty or blank region, and a misspelled field, are refused at the
// create, grant and provision doors, and a null, empty or blank bucket at
// the grant door, before anything is read or written.
func TestAPIStoreRefusesAnEmptyRegionAndUnknownFields(t *testing.T) {
	fx, home, uk, token := regionArmed(t, "code-store-region-empty")
	approveStoreAccount(t, fx, "op@example.com") // so the provision door reads its body
	for _, door := range []string{"", "/grant", "/provision"} {
		for _, body := range []map[string]any{{"region": ""}, {"region": "  "}, {"region": nil}, {"regoin": "eu-west-2"}} {
			status, out := postJSON(t, storeURL(fx, "shop")+door, body, token)
			if status != http.StatusBadRequest {
				t.Fatalf("door %q with %v = %d %v, want 400", door, body, status, out)
			}
		}
	}
	if regionRecord(t, fx, "") != nil {
		t.Fatal("a refused request wrote a record")
	}
	if s, o := postJSON(t, storeURL(fx, "shop"), map[string]any{}, token); s != http.StatusOK {
		t.Fatalf("declare = %d %v", s, o)
	}
	for _, body := range []map[string]any{{"bucket": ""}, {"bucket": "  "}, {"bucket": nil}} {
		status, out := postJSON(t, storeURL(fx, "shop")+"/grant", body, token)
		if status != http.StatusBadRequest || !strings.HasPrefix(out["error"].(string), "bucket is empty") {
			t.Fatalf("grant with %v = %d %v, want 400", body, status, out)
		}
	}
	if rec := regionRecord(t, fx, ""); rec.Grant != nil {
		t.Fatal("a refused grant wrote its block")
	}
	untouched(t, home, "a refused region")
	untouched(t, uk, "a refused region")
}

// Invariant: an explicit adoption grants the named bucket or refuses. The
// grant door answers a bucket other than the one a store has with a 409.
func TestAPIStoreGrantRefusesAnotherBucket(t *testing.T) {
	fx, home, _, token := regionArmed(t, "code-store-region-bucket")
	url := storeURL(fx, "shop")
	if s, o := postJSON(t, url, map[string]any{}, token); s != http.StatusOK {
		t.Fatalf("declare = %d %v", s, o)
	}
	if s, o := postJSON(t, url+"/grant", map[string]any{}, token); s != http.StatusOK {
		t.Fatalf("grant = %d %v", s, o)
	}
	status, out := postJSON(t, url+"/grant", map[string]any{"bucket": "shop-uploads"}, token)
	if status != http.StatusConflict || !strings.Contains(out["error"].(string), "already granted another bucket") {
		t.Fatalf("adopting another bucket = %d %v, want 409", status, out)
	}
	if _, ok := home.Buckets["shop-uploads"]; ok {
		t.Fatal("the refused adoption made the bucket")
	}
}

// A regional store's credentials are sealed by the app's placement, not the
// bucket's region (region secrets key spec, sealKeyFor): shop placed in uk
// with its store's bucket in eu-west-2 gets a secret key the uk region's
// key opens, and the de region's key, which shop is not placed in, does not.
func TestRegionalStoreSealsToTheAppsPlacement(t *testing.T) {
	fx, token, uk, de := rskFixture(t, "code-store-region-seal")
	home := objstore.NewMemProvisioner("eu-west-1")
	far := home.AddRegion("eu-west-2")
	fx.srv.cfg.StoreProvisioner = home
	fx.srv.cfg.StoreDeployment = objstore.Deployment{Backend: "mem", Region: "eu-west-1", BucketPrefix: "carlos-"}
	approveStoreAccount(t, fx, "op@example.com")
	rskRegions(t, fx, "uk")
	body := map[string]any{"env_prefix": "SHOP_S3", "region": "eu-west-2", "unscanned": true}
	if s, o := postJSON(t, storeURL(fx, "shop"), body, token); s != http.StatusOK {
		t.Fatalf("declare = %d %v", s, o)
	}
	if s, o := postJSON(t, storeProvisionURL(fx, "shop"), map[string]any{"region": "eu-west-2", "unscanned": true}, token); s != http.StatusOK {
		t.Fatalf("provision = %d %v", s, o)
	}
	vars := appVars(t, fx, "shop")
	secret := vars["SHOP_S3_SECRET_KEY"]
	if secret.Kind != "secret" || secret.Envelope == "" || len(secret.SealedAlso) != 1 {
		t.Fatalf("SHOP_S3_SECRET_KEY = %+v, want it sealed with one further envelope", secret)
	}
	got, err := rskOpen(t, fx, uk, secret)
	if err != nil {
		t.Fatalf("the uk key cannot open the store's secret: %v", err)
	}
	minted := false
	for _, u := range far.Users {
		for _, sec := range u.Keys {
			minted = minted || sec == got
		}
	}
	if !minted {
		t.Fatalf("opened %q, want a secret the eu-west-2 principal holds (%v)", got, far.Users)
	}
	if _, err := rskOpen(t, fx, de, secret); err == nil {
		t.Fatal("the de key opened a secret for an app not placed there")
	}
}

// Invariant: there is no withdrawn state. CARLOS_STORE_REGIONS governs only
// where new stores are placed; a store granted in eu-west-2 is served there
// after eu-west-2 leaves the list. Plan enforcement tightens both its
// principal's and its writer's policies, rotate and a grant re-run work,
// and teardown empties and deletes the bucket, all in eu-west-2. A new
// store there is refused, and so is the first grant of one declared there
// while it was listed.
func TestAStoreInAnUnlistedRegionIsStillServed(t *testing.T) {
	ctx := context.Background()
	fx, home, uk, token := regionArmed(t, "code-store-region-unlisted")
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	governOps(fx)
	url := storeURL(fx, "shop")
	place := map[string]any{"region": "eu-west-2", "unscanned": true}
	if s, o := postJSON(t, url, place, token); s != http.StatusOK {
		t.Fatalf("declare = %d %v", s, o)
	}
	if s, o := postJSON(t, url+"/grant", place, token); s != http.StatusOK {
		t.Fatalf("grant = %d %v", s, o)
	}
	if _, err := objstore.MintWriteCredentialIn(ctx, fx.rel, fx.srv.cfg.StoreProvisioner, fx.sqid, "shop", "", "owner@example.com", "uploads/", time.Hour, time.Now().UTC()); err != nil {
		t.Fatalf("mint a write credential: %v", err)
	}
	uk.PutObject("carlos-bab-shop", "photo.jpg", []byte("x"))
	if s, o := postJSON(t, storeEnvURL(fx, "shop", "later"), place, token); s != http.StatusOK {
		t.Fatalf("declare later = %d %v", s, o)
	}
	home.Unlist("eu-west-2")

	// Plan enforcement: over the cap, both policies deny writes.
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	st := storageRow(acct, 2_000_000_000, 1_500_000_000, planNow.Add(-10*24*time.Hour))
	st.NoticeAt = planNow.Add(-9 * 24 * time.Hour)
	if err := fx.srv.convergeStorageDeny(ctx, acct, st, true, planNow); err != nil {
		t.Fatalf("plan enforcement: %v", err)
	}
	user := objstore.UserNameIn(fx.sqid, "shop", "")
	if !hasWriteDeny(t, uk.PolicyFor(user)) || !hasWriteDeny(t, uk.PolicyFor(objstore.WriterName(user))) {
		t.Fatalf("policies after enforcement:\nprincipal %s\nwriter %s", uk.PolicyFor(user), uk.PolicyFor(objstore.WriterName(user)))
	}
	if rec := regionRecord(t, fx, ""); rec.WritesDenyApplied == nil || !*rec.WritesDenyApplied {
		t.Fatal("the deny was not recorded as applied")
	}

	// Rotate, and a grant re-run naming the store's region.
	before := regionRecord(t, fx, "").Provisioned.KeyID
	if s, o := postJSON(t, url+"/rotate", map[string]any{}, token); s != http.StatusOK {
		t.Fatalf("rotate = %d %v", s, o)
	}
	if after := regionRecord(t, fx, "").Provisioned.KeyID; after == before || len(uk.Users[user].Keys) != 2 {
		t.Fatalf("rotate minted no key in eu-west-2: %s, keys %v", after, uk.Users[user].Keys)
	}
	if s, o := postJSON(t, url+"/grant", map[string]any{"region": "eu-west-2"}, token); s != http.StatusOK {
		t.Fatalf("grant re-run = %d %v", s, o)
	}

	// A new store in eu-west-2 is refused: the list governs placement.
	status, out := postJSON(t, storeEnvURL(fx, "shop", "eu"), place, token)
	if status != http.StatusBadRequest || !strings.Contains(out["error"].(string), "it makes them in eu-west-1 (CARLOS_STORE_REGIONS)") {
		t.Fatalf("new store in an unlisted region = %d %v, want 400", status, out)
	}
	if rec := regionRecord(t, fx, "eu"); rec != nil {
		t.Fatalf("a refused create wrote a record: %+v", rec)
	}
	status, out = postJSON(t, storeURL(fx, "shop")+"/grant?environment=later", place, token)
	if status != http.StatusConflict || !strings.HasPrefix(out["error"].(string), "this store's region is not one this console makes stores in") {
		t.Fatalf("first grant in an unlisted region = %d %v, want 409", status, out)
	}
	if rec := regionRecord(t, fx, "later"); rec.Grant != nil {
		t.Fatalf("a refused first grant wrote its block: %+v", rec.Grant)
	}
	if _, ok := uk.Buckets["carlos-bab-shop-later"]; ok {
		t.Fatal("a refused first grant made its bucket")
	}

	// Teardown, as the destroy door calls it, deletes the bucket there.
	if err := objstore.TeardownIn(ctx, fx.rel, fx.srv.cfg.StoreProvisioner, fx.srv.cfg.StoreScanner, fx.sqid, "shop", ""); err != nil {
		t.Fatalf("teardown: %v", err)
	}
	if _, ok := uk.Buckets["carlos-bab-shop"]; ok || len(uk.Users) != 0 {
		t.Fatalf("teardown left eu-west-2 estate: buckets %v, users %v", uk.Buckets, uk.Users)
	}
	if regionRecord(t, fx, "") != nil {
		t.Fatal("teardown left the record")
	}
	untouched(t, home, "serving a store in an unlisted region")
}

// Invariant: only placement makes a bucket, and placement needs the region
// listed. After eu-west-2 leaves the list, a grant re-run that reaches the
// walk's bucket step there is refused, with no CreateBucket: a first grant
// interrupted before its bucket was made, a store whose bucket is gone and
// whose delivery has to be repaired, and an intact store holding data whose
// delivery has to be repaired. The intact bucket's contents survive. The
// region listed again, the same re-runs finish.
func TestAnUnlistedRegionMakesNoBucket(t *testing.T) {
	ctx := context.Background()
	fx, home, uk, token := regionArmed(t, "code-store-region-nobucket")
	place := map[string]any{"region": "eu-west-2", "unscanned": true}
	// interrupted: the grant writes its block and the principal, and the
	// bucket step fails, as a walk cut off before CreateBucket leaves it.
	if s, o := postJSON(t, storeEnvURL(fx, "shop", "interrupted"), place, token); s != http.StatusOK {
		t.Fatalf("declare interrupted = %d %v", s, o)
	}
	uk.FailNext = map[string]error{"EnsureBucket": errors.New("cut off")}
	grantInterrupted := storeURL(fx, "shop") + "/grant?environment=interrupted"
	if s, o := postJSON(t, grantInterrupted, place, token); s != http.StatusBadGateway {
		t.Fatalf("interrupted grant = %d %v, want 502", s, o)
	}
	if rec := regionRecord(t, fx, "interrupted"); rec.Grant == nil || rec.Grant.Region != "eu-west-2" || rec.Provisioned != nil {
		t.Fatalf("interrupted record = %+v, want a grant block and no provisioned block", rec)
	}
	// missing: a granted store whose bucket is gone and whose delivered
	// access key is missing, so a re-run has to make the bucket again.
	if s, o := postJSON(t, storeURL(fx, "shop"), place, token); s != http.StatusOK {
		t.Fatalf("declare = %d %v", s, o)
	}
	grantMissing := storeURL(fx, "shop") + "/grant"
	if s, o := postJSON(t, grantMissing, place, token); s != http.StatusOK {
		t.Fatalf("grant = %d %v", s, o)
	}
	delete(uk.Buckets, "carlos-bab-shop")
	if _, err := appconfig.Unset(ctx, fx.rel, release.OpsAccount, "shop", []string{"CARLOS_STORE_ACCESS_KEY"}); err != nil {
		t.Fatal(err)
	}
	// intact: a granted store holding data, whose delivered access key is
	// missing. Nothing about its bucket is wrong; repairing its delivery
	// still reaches the bucket step.
	if s, o := postJSON(t, storeEnvURL(fx, "shop", "intact"), place, token); s != http.StatusOK {
		t.Fatalf("declare intact = %d %v", s, o)
	}
	grantIntact := storeURL(fx, "shop") + "/grant?environment=intact"
	if s, o := postJSON(t, grantIntact, place, token); s != http.StatusOK {
		t.Fatalf("grant intact = %d %v", s, o)
	}
	uk.PutObject("carlos-bab-shop-intact", "photo.jpg", []byte("the app's data"))
	if _, err := appconfig.UnsetEnvironment(ctx, fx.rel, release.OpsAccount, "shop", "intact", []string{"CARLOS_STORE_ACCESS_KEY"}); err != nil {
		t.Fatal(err)
	}
	home.Unlist("eu-west-2")
	creates := uk.BucketCreates
	repairs := map[string]string{"interrupted": grantInterrupted, "missing": grantMissing, "intact": grantIntact}
	for name, url := range repairs {
		status, out := postJSON(t, url, map[string]any{"region": "eu-west-2"}, token)
		want := "this repair would have to create a bucket in eu-west-2, and this console no longer makes stores there (it makes them in eu-west-1). no bucket was created. list eu-west-2 in CARLOS_STORE_REGIONS again to finish the repair"
		if status != http.StatusConflict || out["error"] != want {
			t.Fatalf("%s re-run after unlisting = %d %v, want 409", name, status, out)
		}
	}
	if uk.BucketCreates != creates || home.BucketCreates != 0 {
		t.Fatalf("CreateBucket calls after unlisting: eu-west-2 %d (was %d), home %d; want none", uk.BucketCreates, creates, home.BucketCreates)
	}
	if _, ok := uk.Buckets["carlos-bab-shop"]; ok {
		t.Fatal("a refused re-run made the missing bucket")
	}
	if _, ok := uk.Buckets["carlos-bab-shop-interrupted"]; ok {
		t.Fatal("a refused re-run made the interrupted grant's bucket")
	}
	if rec := regionRecord(t, fx, "interrupted"); rec.Provisioned != nil {
		t.Fatalf("a refused re-run provisioned the interrupted store: %+v", rec.Provisioned)
	}
	if got := uk.Buckets["carlos-bab-shop-intact"]; len(got) != 1 || string(got["photo.jpg"]) != "the app's data" {
		t.Fatalf("the intact bucket after a refused repair = %v, want its object kept", got)
	}
	untouched(t, home, "a refused re-run in an unlisted region")
	// Listed again, the same re-runs make their buckets and finish.
	home.AddRegion("eu-west-2")
	for name, url := range repairs {
		if s, o := postJSON(t, url, map[string]any{"region": "eu-west-2"}, token); s != http.StatusOK {
			t.Fatalf("%s re-run once listed = %d %v", name, s, o)
		}
	}
	if _, ok := uk.Buckets["carlos-bab-shop-interrupted"]; !ok {
		t.Fatal("the interrupted grant has no bucket once its region is listed again")
	}
}

// Invariant: a body that could be read two ways is refused, not read one
// of them. A region, bucket or unscanned field given twice (whatever the
// order of a null, whatever the letter case) and a second JSON value after
// the body are refused at the create, grant and provision doors before
// anything is read or written.
func TestAPIStoreRefusesDuplicateFieldsAndTrailingValues(t *testing.T) {
	const dup = "a field appears more than once in the body. send each field once"
	bodies := map[string]string{
		`{"region":"eu-west-2","region":null,"unscanned":true}`:          dup, // null last
		`{"region":null,"region":"eu-west-2","unscanned":true}`:          dup, // null first
		`{"region":"eu-west-2","region":"eu-west-1","unscanned":true}`:   dup,
		`{"region":"eu-west-2","Region":"eu-west-1","unscanned":true}`:   dup, // case variant
		`{"REGION":"eu-west-2","region":"eu-west-2","unscanned":true}`:   dup,
		`{"region":"eu-west-2","unscanned":true,"unscanned":false}`:      dup,
		`{"region":"eu-west-2","unscanned":null,"Unscanned":true}`:       dup,
		`{"region":"eu-west-2","unscanned":true} {"region":"eu-west-1"}`: "malformed JSON body", // a trailing value
		`{"region":"eu-west-2","unscanned":true}}`:                       "malformed JSON body",
	}
	// One console per door: the CLI's rate limit would otherwise answer
	// before the door reads the body.
	for _, door := range []string{"", "/grant", "/provision"} {
		t.Run("door "+door, func(t *testing.T) {
			fx, home, uk, token := regionArmed(t, "code-store-region-dup")
			approveStoreAccount(t, fx, "op@example.com") // so the provision door reads its body
			for body, want := range bodies {
				code, _, raw := rawReq(t, http.MethodPost, storeURL(fx, "shop")+door, token, body)
				var out map[string]any
				_ = json.Unmarshal([]byte(raw), &out)
				if code != http.StatusBadRequest || out["error"] != want {
					t.Fatalf("door %q with %s = %d %s, want 400 %q", door, body, code, raw, want)
				}
			}
			if regionRecord(t, fx, "") != nil {
				t.Fatal("a refused request wrote a record")
			}
			untouched(t, home, "a refused body")
			untouched(t, uk, "a refused body")
		})
	}
	// The grant door's bucket, against a declaration at home.
	fx, home, uk, token := regionArmed(t, "code-store-region-dup-bucket")
	if s, o := postJSON(t, storeEnvURL(fx, "shop", "home"), map[string]any{}, token); s != http.StatusOK {
		t.Fatalf("declare = %d %v", s, o)
	}
	for _, body := range []string{`{"bucket":"shop-uploads","bucket":null}`, `{"bucket":null,"bucket":"shop-uploads"}`, `{"Bucket":"shop-uploads","bucket":"shop-other"}`} {
		code, _, raw := rawReq(t, http.MethodPost, storeURL(fx, "shop")+"/grant?environment=home", token, body)
		var out map[string]any
		_ = json.Unmarshal([]byte(raw), &out)
		if code != http.StatusBadRequest || out["error"] != dup {
			t.Fatalf("grant with %s = %d %s, want 400", body, code, raw)
		}
	}
	if rec := regionRecord(t, fx, "home"); rec.Grant != nil {
		t.Fatal("a refused grant wrote its block")
	}
	untouched(t, home, "a refused body")
	untouched(t, uk, "a refused body")
	// One value, then only white space, is an ordinary body.
	code, _, raw := rawReq(t, http.MethodPost, storeEnvURL(fx, "shop", "uk"), token, "{\"region\":\"eu-west-2\",\"unscanned\":true}\n  ")
	if code != http.StatusOK {
		t.Fatalf("create with trailing white space = %d %s", code, raw)
	}
}
