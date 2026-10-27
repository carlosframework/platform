package console

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The approved copy rows the ship door speaks (docs/superpowers/plans/
// 2026-10-24-edge-asset-cache-copy.md).
const (
	eac4Text  = "asset path / would cache every page on the site. name the folder your build writes to, for example /assets/."
	eac8Text  = "a static site is already served from every region, so it has no asset folders to declare. leave --assets off."
	eac21Text = "version v1 was already shipped with different asset folders. ship a new version to change them."
)

// metaPartAssets is metaPart with an assets block, the way `carlos ship
// --assets` sends it.
func metaPartAssets(t *testing.T, version, kind string, paths ...string) shipPart {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"version": version, "kind": kind, "assets": map[string]any{"paths": paths}})
	if err != nil {
		t.Fatal(err)
	}
	return shipPart{name: "meta", body: raw}
}

// The account the ship-door tests ship under.
const (
	shipAssetsAccountID int64 = 2
	shipAssetsAccount         = "abc"
)

// shipAssetsFixture is the console fixture with an account abc, owned by the
// fixture's signed-in person, holding an app named shop, and the shop
// releases URL.
func shipAssetsFixture(t *testing.T, code string) (*consoleFixture, string, string) {
	t.Helper()
	fx := newConsoleFixture(t)
	liftShipBudget(fx)
	now := time.Now()
	if err := fx.st.CreateAccount(shipAssetsAccountID, shipAssetsAccount, "Shop", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(shipAssetsAccountID, "shop", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", code)
	return fx, token, fx.ts.URL + "/api/cli/apps/" + shipAssetsAccount + "/shop/releases"
}

func assetPathsOf(v any) []string {
	m, _ := v.(map[string]any)
	raw, _ := m["paths"].([]any)
	var out []string
	for _, p := range raw {
		s, _ := p.(string)
		out = append(out, s)
	}
	return out
}

func samePathList(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestAPIShipCarriesAssetsIntoTheManifest(t *testing.T) {
	fx, token, u := shipAssetsFixture(t, "code-ship-assets")
	art := shipPart{name: "linux-arm64", body: randomBytes(t, 64)}
	code, out := postShip(t, u, token, []shipPart{metaPartAssets(t, "v1", "binary", "/assets/", "/img/"), art})
	if code != http.StatusCreated {
		t.Fatalf("ship = %d %v, want 201", code, out)
	}
	m, err := release.GetManifest(context.Background(), fx.rel, shipAssetsAccount, "shop", "v1")
	if err != nil {
		t.Fatal(err)
	}
	if m.Assets == nil || !samePathList(m.Assets.Paths, []string{"/assets/", "/img/"}) {
		t.Fatalf("stored assets = %+v, want [/assets/ /img/]", m.Assets)
	}
}

// TestAPIShipRefusesBadAssets: a CLI that skipped its own check (this body is
// hand-built) meets the same grammar at the door, before any part is read or
// anything stored.
func TestAPIShipRefusesBadAssets(t *testing.T) {
	fx, token, u := shipAssetsFixture(t, "code-ship-assets-bad")
	code, out := postShip(t, u, token, []shipPart{metaPartAssets(t, "v1", "binary", "/"), {name: "linux-arm64", body: randomBytes(t, 8)}})
	if code != http.StatusBadRequest || out["error"] != eac4Text {
		t.Fatalf("ship with / = %d %v, want 400 %q", code, out, eac4Text)
	}
	if _, err := release.GetManifest(context.Background(), fx.rel, shipAssetsAccount, "shop", "v1"); err == nil {
		t.Fatal("a refused ship stored a manifest")
	}
}

func TestAPIShipRefusesAssetsOnStatic(t *testing.T) {
	fx, token, u := shipAssetsFixture(t, "code-ship-assets-static")
	for _, paths := range [][]string{{"/assets/"}, {}} {
		code, out := postShip(t, u, token, []shipPart{metaPartAssets(t, "v1", "static", paths...), {name: "site.tar.gz", body: randomBytes(t, 8)}})
		if code != http.StatusBadRequest || out["error"] != eac8Text {
			t.Fatalf("static ship with assets %q = %d %v, want 400 %q", paths, code, out, eac8Text)
		}
	}
	if _, err := release.GetManifest(context.Background(), fx.rel, shipAssetsAccount, "shop", "v1"); err == nil {
		t.Fatal("a refused ship stored a manifest")
	}
}

// TestAPIShipRefusesReassetingAReship: a re-ship of a stored version with
// other folders, or with none, or adding some to a version stored without
// them, is a different release and meets 409, the capability block's rule.
// The same folders in another order are the same declaration.
func TestAPIShipRefusesReassetingAReship(t *testing.T) {
	fx, token, u := shipAssetsFixture(t, "code-ship-assets-reship")
	art := shipPart{name: "linux-arm64", body: randomBytes(t, 64)}
	if code, out := postShip(t, u, token, []shipPart{metaPartAssets(t, "v1", "binary", "/assets/", "/img/"), art}); code != http.StatusCreated {
		t.Fatalf("ship = %d %v", code, out)
	}
	if code, out := postShip(t, u, token, []shipPart{metaPartAssets(t, "v1", "binary", "/img/", "/assets/"), art}); code != http.StatusOK {
		t.Fatalf("re-ship, folders reordered = %d %v, want 200", code, out)
	}
	for name, meta := range map[string]shipPart{
		"other folders": metaPartAssets(t, "v1", "binary", "/assets/"),
		"no folders":    metaPart(t, "v1", "binary"),
	} {
		if code, out := postShip(t, u, token, []shipPart{meta, art}); code != http.StatusConflict || out["error"] != eac21Text {
			t.Fatalf("re-ship with %s = %d %v, want 409 %q", name, code, out, eac21Text)
		}
	}
	m, err := release.GetManifest(context.Background(), fx.rel, shipAssetsAccount, "shop", "v1")
	if err != nil || m.Assets == nil || !samePathList(m.Assets.Paths, []string{"/assets/", "/img/"}) {
		t.Fatalf("stored assets = %+v, %v, want them unchanged", m.Assets, err)
	}

	plain := shipPart{name: "linux-arm64", body: randomBytes(t, 64)}
	if code, out := postShip(t, u, token, []shipPart{metaPart(t, "v2", "binary"), plain}); code != http.StatusCreated {
		t.Fatalf("ship v2 = %d %v", code, out)
	}
	code, out := postShip(t, u, token, []shipPart{metaPartAssets(t, "v2", "binary", "/assets/"), plain})
	if code != http.StatusConflict {
		t.Fatalf("re-ship adding folders = %d %v, want 409", code, out)
	}
}

// TestAPIShipEchoesTheStoredAssets: both success answers echo what is on
// record, and a ship that declared none echoes no key.
func TestAPIShipEchoesTheStoredAssets(t *testing.T) {
	_, token, u := shipAssetsFixture(t, "code-ship-assets-echo")
	art := shipPart{name: "linux-arm64", body: randomBytes(t, 64)}
	code, out := postShip(t, u, token, []shipPart{metaPartAssets(t, "v1", "binary", "/assets/", "/img/"), art})
	if code != http.StatusCreated || !samePathList(assetPathsOf(out["assets"]), []string{"/assets/", "/img/"}) {
		t.Fatalf("ship = %d %v, want 201 echoing the folders", code, out)
	}
	code, out = postShip(t, u, token, []shipPart{metaPartAssets(t, "v1", "binary", "/img/", "/assets/"), art})
	if code != http.StatusOK || !samePathList(assetPathsOf(out["assets"]), []string{"/assets/", "/img/"}) {
		t.Fatalf("re-ship = %d %v, want 200 echoing the stored order", code, out)
	}
	code, out = postShip(t, u, token, []shipPart{metaPart(t, "v2", "binary"), {name: "linux-arm64", body: randomBytes(t, 64)}})
	if code != http.StatusCreated {
		t.Fatalf("ship v2 = %d %v", code, out)
	}
	if _, present := out["assets"]; present {
		t.Fatalf("a ship with no folders echoes assets: %v", out)
	}
}

// A rootfs release carries its asset folders the way a binary one does: the
// manifest records them, the answer echoes them (checkAssetsEcho), records
// created before generations existed are given one on the new-ship path and
// the re-ship path alike (mintShippedAssets), a partly failed backfill is a
// 502 that shipping the same version again finishes, and a re-ship with other
// folders is the same 409 (EAC-21). Without this the rootfs path would drop
// the block it was sent, or store it and leave the old records publishing
// nothing.
func TestAPIShipRootfsCarriesAssets(t *testing.T) {
	fx := rootfsShipFixture(t)
	// bab, not abc: the rootfs fixture ships as the ops account, whose sqid
	// is bab, and every rootfs door test shares it.
	const acct = "bab"
	ctx := context.Background()
	// The records are a rootfs app's instances, minted rootfs-v1: binary
	// instances made before the first release would refuse a first rootfs
	// ship (RFS-4-C11, Plan 4 Task 5).
	alwaysOn := false
	for _, host := range []string{"shop.example.com", "shop-2.example.com"} {
		if err := provision.CreateRecord(ctx, fx.fx.rel, provision.Record{
			Schema: 1, Host: host, Slug: strings.SplitN(host, ".", 2)[0], App: "shop", Account: acct,
			Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC(),
			Runtime: provision.RuntimeRootfsV1, Hibernate: &alwaysOn,
		}); err != nil {
			t.Fatal(err)
		}
	}
	gen := func(host string) string {
		t.Helper()
		rec, err := provision.GetRecord(ctx, fx.fx.rel, acct, "shop", host)
		if err != nil {
			t.Fatal(err)
		}
		return rec.AssetGen
	}
	echoed := func(out map[string]any) []string {
		a, _ := out["assets"].(map[string]any)
		raw, _ := a["paths"].([]any)
		var paths []string
		for _, p := range raw {
			s, _ := p.(string)
			paths = append(paths, s)
		}
		return paths
	}
	img := randomBytes(t, 64<<10)
	with := rootfsFields("0.1.0-1", len(img), false)
	with["assets"] = map[string]any{"paths": []string{"/assets/"}}
	ship := func() (int, map[string]any) {
		return postShip(t, fx.url("shop"), fx.token, []shipPart{metaOf(t, with), {name: "rootfs-linux-arm64", body: img}})
	}

	// The first ship: stored, then one record's backfill fails.
	fs := failRecords(fx.fx)
	fs.fail(provision.RecordKey(acct, "shop", "shop-2.example.com"))
	status, out := ship()
	if status != http.StatusBadGateway {
		t.Fatalf("first ship with a failing backfill = %d %v, want 502", status, out)
	}
	if msg, _ := out["error"].(string); !strings.Contains(msg, "shop-2.example.com") || strings.Contains(msg, "shop.example.com,") {
		t.Fatalf("502 = %v, want it to name shop-2.example.com only", out)
	}
	m, err := release.GetManifest(ctx, fx.fx.rel, acct, "shop", "0.1.0-1")
	if err != nil || m.Assets == nil || !samePathList(m.Assets.Paths, []string{"/assets/"}) {
		t.Fatalf("stored assets = %+v, %v, want [/assets/]", m.Assets, err)
	}
	first := gen("shop.example.com")
	if !assetGenRE.MatchString(first) || gen("shop-2.example.com") != "" {
		t.Fatalf("after the failed backfill: %q and %q", first, gen("shop-2.example.com"))
	}

	// Shipping the same version again finishes the backfill, keeps the
	// generation already drawn, and echoes the stored folders.
	fs.fail("")
	status, out = ship()
	if status != http.StatusOK || !samePathList(echoed(out), []string{"/assets/"}) {
		t.Fatalf("re-ship = %d %v, want 200 echoing [/assets/]", status, out)
	}
	if got := gen("shop-2.example.com"); !assetGenRE.MatchString(got) {
		t.Fatalf("the re-ship did not mint shop-2.example.com: %q", got)
	}
	if got := gen("shop.example.com"); got != first {
		t.Fatalf("the re-ship replaced a minted generation: %q -> %q", first, got)
	}

	// A new version that ships whole answers 201 with the echo.
	with["version"] = "0.1.0-2"
	if status, out := ship(); status != http.StatusCreated || !samePathList(echoed(out), []string{"/assets/"}) {
		t.Fatalf("second version = %d %v, want 201 echoing [/assets/]", status, out)
	}

	status, out = postShip(t, fx.url("shop"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-1", len(img), false), {name: "rootfs-linux-arm64", body: img}})
	wantRefusal(t, "no folders", status, out, http.StatusConflict, "version 0.1.0-1 was already shipped with different asset folders. ship a new version to change them.")
	fx.assertScratchEmpty(t)
}
