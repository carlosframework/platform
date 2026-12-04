package console

// G6 Task 3: the enable door (PUT .../instances-manifest) binds a born-HA
// app's manifest Pool and Regions from its row, on the manifest's FIRST
// create only, re-checking the pool gate and the region there. A legacy app
// (no ha_pool on its row) is untouched, and an update whose manifest pool
// is not the row's is a 409 that writes nothing.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// haEnableAppsDomain is the Task 3 worlds' PLATFORM_APPS_DOMAIN: the enable
// door answers 503 without one, so the door writes Domain
// bab.apps.example.test and an app's own apex is <app>.bab.apps.example.test.
const haEnableAppsDomain = "apps.example.test"

func haEnableHost(app string) string { return app + ".bab." + haEnableAppsDomain }

// haEnableWorld is haPoolWorldNew with an apps domain, owning the fixture
// contract's success control: before it returns, a PLAIN app plainapp
// enables with 200 and an instance create at its own apex answers 201.
// That home create enters the legacy leftover check, which opens the home
// LTX reader, so the control runs with an empty, working reader; the
// world's rejecting reader is back before any test request. The control,
// data and home stores' counters are reset, so a test's assertions see
// only its own requests.
func haEnableWorld(t *testing.T, region string, tweak func(*Config)) *haPoolWorld {
	t.Helper()
	w := haPoolWorldNew(t, region, "ha", func(c *Config) {
		c.AppsDomain = haEnableAppsDomain
		if tweak != nil {
			tweak(c)
		}
	})
	if _, err := w.st.CreateAppIn(OpsAccountID, "plainapp", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	reject, root := w.srv.dbReplica, t.TempDir()
	w.srv.dbReplica = rootReplica(func(_ context.Context, prefix string) (replicaReader, error) {
		return lsfile.NewReplicaClient(filepath.Join(root, prefix)), nil
	})
	if code, res := w.enable(t, "plainapp", `{}`); code != http.StatusOK || res["pool"] != "" || res["regions"] != nil {
		t.Fatalf("world control: plain enable = %d %v, want 200 with no pool or regions", code, res)
	}
	if code, _, out := rawReq(t, http.MethodPost, instancesURL(w.consoleFixture, "bab", "plainapp"), w.token,
		fmt.Sprintf(`{"host":%q}`, haEnableHost("plainapp"))); code != http.StatusCreated {
		t.Fatalf("world control: plain instance create = %d %s, want 201", code, out)
	}
	w.srv.dbReplica = reject
	w.track()
	w.data.reset()
	w.home.reset()
	return w
}

// enable PUTs body to app's enable door as the world's person.
func (w *haPoolWorld) enable(t *testing.T, app, body string) (int, map[string]any) {
	t.Helper()
	code, _, out := rawReq(t, http.MethodPut, enableURL(w.consoleFixture, "bab", app), w.token, body)
	var res map[string]any
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("enable %s: body %q: %v", app, out, err)
	}
	return code, res
}

// haApp writes a born-HA app row: pool ha at region (record vocabulary).
func (w *haPoolWorld) haApp(t *testing.T, app, region string) {
	t.Helper()
	if _, err := w.st.CreateHAAppInRegion(OpsAccountID, app, "paul@keymail.dev", region, "chosen", "ha", time.Now()); err != nil {
		t.Fatal(err)
	}
}

// manifestOf reads app's manifest; nil when there is none.
func (w *haPoolWorld) manifestOf(t *testing.T, app string) (*provision.Manifest, string) {
	t.Helper()
	m, etag, err := provision.GetManifestETag(context.Background(), w.evidence, "bab", app)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return m, etag
}

// storeModeManifest writes app's manifest as an operator's store-mode
// write does, under the door's own domain.
func (w *haPoolWorld) storeModeManifest(t *testing.T, app, pool string, regions []string) {
	t.Helper()
	enableInstances(t, w.consoleFixture, app, provision.Manifest{Schema: 1, App: app,
		Domain: "bab." + haEnableAppsDomain, Pool: pool, Channel: "stable", Regions: regions})
}

// refused runs req, a request the test expects refused, and proves it had
// no side effects: its witnessed bucket operations (puts and deletes
// whether or not they succeeded, and every listing) are exactly allow.Ops,
// every bucket object's bytes are as they were (an absent manifest stays
// absent), every console database table is unchanged (no audit row), and
// the regional data and home stores saw no write and no LIST.
func (w *haPoolWorld) refused(t *testing.T, what string, allow haAllow, req func()) {
	t.Helper()
	snap := &haRegionWorld{consoleFixture: w.consoleFixture}
	bucket, db := snap.bucketSnap(t), snap.dbSnap(t)
	w.data.reset()
	w.home.reset()
	var mu sync.Mutex
	var ops []string
	ds := w.evidence.(*deletableStore)
	ds.setOpWitness(func(op, key string) {
		mu.Lock()
		defer mu.Unlock()
		ops = append(ops, op+" "+key)
	})
	req()
	ds.setOpWitness(nil)
	mu.Lock()
	defer mu.Unlock()
	got, want := slices.Sorted(slices.Values(ops)), slices.Sorted(slices.Values(allow.Ops))
	if !slices.Equal(got, want) {
		t.Errorf("%s: the refused request's bucket operations = %v, want exactly %v", what, got, want)
	}
	after := snap.bucketSnap(t)
	before := maps.Clone(bucket)
	for _, k := range allow.Changed {
		delete(after, k)
		delete(before, k)
	}
	if !maps.Equal(after, before) {
		t.Errorf("%s: the bucket changed: %v", what, mapDiff(before, after))
	}
	if got := snap.dbSnap(t); !maps.Equal(got, db) {
		t.Errorf("%s: the console database changed: %v", what, mapDiff(db, got))
	}
	if writes, pages := w.data.counts(); writes != 0 || len(pages) != 0 {
		t.Errorf("%s: the regional data store was touched: %d %v", what, writes, pages)
	}
	if writes, pages := w.home.counts(); writes != 0 || len(pages) != 0 {
		t.Errorf("%s: the home store was touched: %d %v", what, writes, pages)
	}
}

// wantManifest asserts app's manifest binds pool and regions.
func wantManifest(t *testing.T, what string, m *provision.Manifest, pool string, regions []string) {
	t.Helper()
	if m == nil || m.Pool != pool || !slices.Equal(m.Regions, regions) || (regions == nil) != (m.Regions == nil) ||
		m.Domain != "bab."+haEnableAppsDomain {
		t.Fatalf("%s: manifest = %+v, want pool %q regions %#v under bab.%s", what, m, pool, regions, haEnableAppsDomain)
	}
}

// wantBody asserts the enable door's answer: 200 with pool and regions.
func wantBody(t *testing.T, what string, code int, res map[string]any, pool string, regions []string) {
	t.Helper()
	var got []string
	if raw, ok := res["regions"].([]any); ok {
		for _, r := range raw {
			s, _ := r.(string)
			got = append(got, s)
		}
	}
	if code != http.StatusOK || res["pool"] != pool || !slices.Equal(got, regions) || (regions == nil) != (res["regions"] == nil) {
		t.Fatalf("%s = %d %v, want 200 pool %q regions %#v", what, code, res, pool, regions)
	}
}

// haInstanceRegionOps are the instance create door's reads before its
// region allow-list refuses (traced): the host's domain claims, then the
// edges files and box snapshots. A region refusal makes exactly these and
// writes nothing.
func haInstanceRegionOps() []string {
	return []string{"list domains/", "list control/edges/", "list status/boxes/"}
}

// TestEnableHAFirstCreateBindsPoolAndRegion: a born-HA app's first enable
// binds its row's pool and region, and an instance naming no region is
// born HA there.
func TestEnableHAFirstCreateBindsPoolAndRegion(t *testing.T) {
	w := haEnableWorld(t, "us", nil)
	w.haApp(t, "haapp", "us")
	code, res := w.enable(t, "haapp", `{}`)
	wantBody(t, "first enable", code, res, "ha", []string{"us"})
	m, _ := w.manifestOf(t, "haapp")
	wantManifest(t, "first enable", m, "ha", []string{"us"})
	host := haEnableHost("haapp")
	if code, _, out := rawReq(t, http.MethodPost, instancesURL(w.consoleFixture, "bab", "haapp"), w.token,
		fmt.Sprintf(`{"host":%q}`, host)); code != http.StatusCreated {
		t.Fatalf("instance create = %d %s, want 201", code, out)
	}
	rec, err := provision.GetRecord(context.Background(), w.evidence, "bab", "haapp", host)
	if err != nil || !rec.HA || rec.Pool != "ha" || rec.Region != "us" {
		t.Fatalf("record = %+v %v, want HA in pool ha at us", rec, err)
	}
}

// TestEnableHAHomeRegion (Review Focus 1, dev's shape): the home is the HA
// region. The row's region is "", so the manifest's Regions is [""]; an
// instance naming the home's code is born HA there and any other region is
// refused.
func TestEnableHAHomeRegion(t *testing.T) {
	w := haEnableWorld(t, "ie", nil)
	w.haApp(t, "haapp", "")
	code, res := w.enable(t, "haapp", `{}`)
	wantBody(t, "home enable", code, res, "ha", []string{""})
	m, _ := w.manifestOf(t, "haapp")
	wantManifest(t, "home enable", m, "ha", []string{""})
	host := haEnableHost("haapp")
	post := func(region string) (int, string) {
		code, _, out := rawReq(t, http.MethodPost, instancesURL(w.consoleFixture, "bab", "haapp"), w.token,
			fmt.Sprintf(`{"host":%q,"region":%q}`, host, region))
		return code, out
	}
	w.refused(t, "an instance in us", haAllow{Ops: haInstanceRegionOps()}, func() {
		// The refusal names the home by its code, never as an empty name
		// (branch review R1, Astra P2).
		code, out := post("us")
		var res map[string]any
		_ = json.Unmarshal([]byte(out), &res)
		if want := "region us is not one this app runs in — allowed: ie"; code != http.StatusBadRequest || errOf(res) != want {
			t.Errorf("instance in us = %d %s, want 400 %q", code, out, want)
		}
	})
	// Control: the same create naming the home.
	if code, out := post("ie"); code != http.StatusCreated {
		t.Fatalf("instance in ie = %d %s, want 201", code, out)
	}
	rec, err := provision.GetRecord(context.Background(), w.evidence, "bab", "haapp", host)
	if err != nil || !rec.HA || rec.Pool != "ha" || rec.Region != "" {
		t.Fatalf("record = %+v %v, want HA in pool ha at the home", rec, err)
	}
}

// TestEnableHAInstanceOtherRegionRefused: an enabled born-HA app's
// instance in another region is refused, naming the allow-list.
func TestEnableHAInstanceOtherRegionRefused(t *testing.T) {
	w := haEnableWorld(t, "us", nil)
	w.haApp(t, "haapp", "us")
	if code, res := w.enable(t, "haapp", `{}`); code != http.StatusOK {
		t.Fatalf("enable = %d %v", code, res)
	}
	host := haEnableHost("haapp")
	w.refused(t, "an instance in ie", haAllow{Ops: haInstanceRegionOps()}, func() {
		code, _, out := rawReq(t, http.MethodPost, instancesURL(w.consoleFixture, "bab", "haapp"), w.token,
			fmt.Sprintf(`{"host":%q,"region":"ie"}`, host))
		var res map[string]any
		_ = json.Unmarshal([]byte(out), &res)
		if want := "region ie is not one this app runs in — allowed: us"; code != http.StatusBadRequest || errOf(res) != want {
			t.Errorf("instance in ie = %d %s, want 400 %q", code, out, want)
		}
	})
	// Control: the same create in the app's region.
	if code, _, out := rawReq(t, http.MethodPost, instancesURL(w.consoleFixture, "bab", "haapp"), w.token,
		fmt.Sprintf(`{"host":%q,"region":"us"}`, host)); code != http.StatusCreated {
		t.Fatalf("instance in us = %d %s, want 201", code, out)
	}
}

// TestEnableHALegacyPooledUnchanged (G6-2.8): an app with no ha_pool on its
// row (every app before G6, the canaries included) behaves exactly as
// before: its operator-written pool and regions ride through an update,
// and its first enable writes none.
func TestEnableHALegacyPooledUnchanged(t *testing.T) {
	w := haEnableWorld(t, "us", nil)
	for _, c := range []struct {
		app, pool string
		regions   []string
	}{
		{"legacyother", "other", []string{"de"}},
		{"legacyha", "ha", nil},
	} {
		if _, err := w.st.CreateAppIn(OpsAccountID, c.app, "paul@keymail.dev", time.Now()); err != nil {
			t.Fatal(err)
		}
		w.storeModeManifest(t, c.app, c.pool, c.regions)
		code, res := w.enable(t, c.app, `{"channel":"beta"}`)
		wantBody(t, c.app+" update", code, res, c.pool, c.regions)
		m, _ := w.manifestOf(t, c.app)
		wantManifest(t, c.app+" update", m, c.pool, c.regions)
		if m.Channel != "beta" {
			t.Fatalf("%s: channel %q, want beta", c.app, m.Channel)
		}
	}
	if _, err := w.st.CreateAppIn(OpsAccountID, "legacynew", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	code, res := w.enable(t, "legacynew", `{}`)
	wantBody(t, "legacy first enable", code, res, "", nil)
	m, _ := w.manifestOf(t, "legacynew")
	wantManifest(t, "legacy first enable", m, "", nil)
}

// TestEnableHAExistingManifestOtherPool: a born-HA app whose manifest
// carries another pool (an operator's store-mode write) is refused, the
// manifest untouched; with its own pool, an update keeps it.
func TestEnableHAExistingManifestOtherPool(t *testing.T) {
	w := haEnableWorld(t, "us", nil)
	w.haApp(t, "haapp", "us")
	w.storeModeManifest(t, "haapp", "other", []string{"us"})
	w.refused(t, "pool other", haAllow{}, func() {
		code, res := w.enable(t, "haapp", `{"channel":"beta"}`)
		wantHARefusal(t, "update over pool other", code, res, http.StatusConflict, haCopyPoolMismatch, "")
	})
	// Control: the same update over the app's own pool.
	w.storeModeManifest(t, "haapp", "ha", []string{"us"})
	code, res := w.enable(t, "haapp", `{"channel":"beta"}`)
	wantBody(t, "update over pool ha", code, res, "ha", []string{"us"})
	if m, _ := w.manifestOf(t, "haapp"); m == nil || m.Pool != "ha" || m.Channel != "beta" {
		t.Fatalf("manifest = %+v, want pool ha on beta", m)
	}
}

// TestEnableHARecreatedNameDoesNotInherit: a plain app created under a
// purged born-HA app's name reads its own row, so its first enable binds
// nothing.
func TestEnableHARecreatedNameDoesNotInherit(t *testing.T) {
	w := haEnableWorld(t, "us", nil)
	w.haApp(t, "haapp", "us")
	if pool, _, err := w.st.AppHAPool(context.Background(), OpsAccountID, "haapp"); err != nil || pool != "ha" {
		t.Fatalf("fixture: AppHAPool = %q %v, want ha", pool, err)
	}
	if err := w.st.TrashAppRow(OpsAccountID, "haapp", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := w.st.PurgeAppRow(OpsAccountID, "haapp"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.st.CreateAppIn(OpsAccountID, "haapp", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	code, res := w.enable(t, "haapp", `{}`)
	wantBody(t, "recreated enable", code, res, "", nil)
	m, _ := w.manifestOf(t, "haapp")
	wantManifest(t, "recreated enable", m, "", nil)
}

// TestEnableHARemovedAccountRefused: an account taken off
// CONSOLE_HA_POOL_ACCOUNTS after its HA app was created cannot write the
// app's first manifest.
func TestEnableHARemovedAccountRefused(t *testing.T) {
	w := haEnableWorld(t, "us", func(c *Config) { c.HAPoolAccounts = nil })
	w.haApp(t, "haapp", "us")
	w.refused(t, "removed account", haAllow{}, func() {
		code, res := w.enable(t, "haapp", `{}`)
		wantHARefusal(t, "removed account enable", code, res, http.StatusForbidden, haCopyNotAllowed, haPoolNotAllowedCode)
	})
	if m, _ := w.manifestOf(t, "haapp"); m != nil {
		t.Fatalf("refused enable wrote %+v", m)
	}
	// Control: the same enable with the account listed.
	w.srv.cfg.HAPoolAccounts = []string{"bab"}
	code, res := w.enable(t, "haapp", `{}`)
	wantBody(t, "listed enable", code, res, "ha", []string{"us"})
}

// addHAPool lists pool in region's ha_pools, as a capacity config naming
// it there would (NewServer's parse): the region's pools and the
// restricted set.
func addHAPool(srv *Server, region, pool string) {
	srv.haPools[region] = append(slices.Clone(srv.haPools[region]), pool)
	srv.haRestrictedPools[pool] = true
}

// TestEnableHARegionNoLongerHA: a born-HA app whose region is no longer
// HA-scoped for its pool cannot write its first manifest. Each refusal is
// followed by the same enable with the refused condition removed.
func TestEnableHARegionNoLongerHA(t *testing.T) {
	w := haEnableWorld(t, "us", nil)
	setRegion := func(app, region string) {
		t.Helper()
		if _, err := w.st.db.Exec(`UPDATE apps SET region = ? WHERE account_id = ? AND app = ?`, region, OpsAccountID, app); err != nil {
			t.Fatal(err)
		}
	}
	noManifest := func(app string) {
		t.Helper()
		if m, _ := w.manifestOf(t, app); m != nil {
			t.Fatalf("refused enable of %s wrote %+v", app, m)
		}
	}

	// A region that is not HA at all.
	w.haApp(t, "haapp", "uk")
	w.refused(t, "region uk", haAllow{}, func() {
		code, res := w.enable(t, "haapp", `{}`)
		wantHARefusal(t, "enable in uk", code, res, http.StatusConflict, fmt.Sprintf(haCopyRegion, w.srv.offlinePlace("uk")), "")
	})
	noManifest("haapp")
	// Control: the same app, its region HA again.
	setRegion("haapp", "us")
	code, res := w.enable(t, "haapp", `{}`)
	wantBody(t, "enable in us", code, res, "ha", []string{"us"})

	// A region switched off (dropped from CONSOLE_HA_REGIONS) that still
	// lists the pool: HA-region membership is checked on its own.
	w.haApp(t, "switched", "us")
	w.srv.cfg.HARegions = nil
	if !w.srv.poolInHAPools("us", "ha") {
		t.Fatal("fixture: us no longer lists pool ha")
	}
	w.refused(t, "us switched off", haAllow{}, func() {
		code, res := w.enable(t, "switched", `{}`)
		wantHARefusal(t, "enable with us switched off", code, res, http.StatusConflict, fmt.Sprintf(haCopyRegion, w.srv.offlinePlace("us")), "")
	})
	noManifest("switched")
	// Control: the same enable with us switched on again.
	w.srv.cfg.HARegions = []string{"us"}
	code, res = w.enable(t, "switched", `{}`)
	wantBody(t, "enable with us switched on", code, res, "ha", []string{"us"})

	// A pool the HA region does not list (an unrestricted one, so the pool
	// gate passes).
	if _, err := w.st.CreateHAAppInRegion(OpsAccountID, "otherpool", "paul@keymail.dev", "us", "chosen", "other", time.Now()); err != nil {
		t.Fatal(err)
	}
	w.refused(t, "pool other in us", haAllow{}, func() {
		code, res := w.enable(t, "otherpool", `{}`)
		wantHARefusal(t, "enable pool other", code, res, http.StatusConflict, fmt.Sprintf(haCopyRegion, w.srv.offlinePlace("us")), "")
	})
	noManifest("otherpool")
	// Control: the same enable once us lists pool other (bab is on the
	// allowlist, so the now-restricted pool passes the gate).
	addHAPool(w.srv, "us", "other")
	code, res = w.enable(t, "otherpool", `{}`)
	wantBody(t, "enable pool other listed", code, res, "other", []string{"us"})
}

// TestEnableHAManifestForBrowser: enableHAManifest (the browser create's
// enable, Task 6) writes the bound manifest once, leaves it alone after,
// and refuses a region no longer HA without writing.
func TestEnableHAManifestForBrowser(t *testing.T) {
	w := haEnableWorld(t, "us", nil)
	acct, err := w.st.AccountByID(OpsAccountID)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	w.haApp(t, "haapp", "us")
	if ref := w.srv.enableHAManifest(ctx, acct, "haapp", "203.0.113.9"); ref != nil {
		t.Fatalf("first enableHAManifest = %+v", ref)
	}
	m, etag := w.manifestOf(t, "haapp")
	wantManifest(t, "browser enable", m, "ha", []string{"us"})
	events, err := w.st.Events(OpsAccountID, "haapp", 5)
	if err != nil {
		t.Fatal(err)
	}
	if want := "enabled instances under bab." + haEnableAppsDomain + " (console)"; len(events) == 0 ||
		events[0].Action != "instance-enable" || (events[0].Detail != want && events[0].Message != want) {
		t.Fatalf("audit = %+v, want instance-enable %q", events, want)
	}
	w.refused(t, "second browser enable", haAllow{}, func() {
		if ref := w.srv.enableHAManifest(ctx, acct, "haapp", "203.0.113.9"); ref != nil {
			t.Errorf("second enableHAManifest = %+v, want nil", ref)
		}
	})
	if _, again := w.manifestOf(t, "haapp"); again != etag {
		t.Fatalf("second enableHAManifest rewrote the manifest: etag %q -> %q", etag, again)
	}
	w.haApp(t, "ukapp", "uk")
	w.refused(t, "browser enable in uk", haAllow{}, func() {
		ref := w.srv.enableHAManifest(ctx, acct, "ukapp", "203.0.113.9")
		if want := fmt.Sprintf(haCopyRegion, w.srv.offlinePlace("uk")); ref == nil || ref.Status != http.StatusConflict || ref.Msg != want {
			t.Errorf("enableHAManifest in uk = %+v, want 409 %q", ref, want)
		}
	})
	if m, _ := w.manifestOf(t, "ukapp"); m != nil {
		t.Fatalf("refused enableHAManifest wrote %+v", m)
	}
	// Control: the same call once ukapp's region is HA.
	if _, err := w.st.db.Exec(`UPDATE apps SET region = 'us' WHERE account_id = ? AND app = 'ukapp'`, OpsAccountID); err != nil {
		t.Fatal(err)
	}
	if ref := w.srv.enableHAManifest(ctx, acct, "ukapp", "203.0.113.9"); ref != nil {
		t.Fatalf("enableHAManifest in us = %+v, want nil", ref)
	}
	m, _ = w.manifestOf(t, "ukapp")
	wantManifest(t, "browser enable in us", m, "ha", []string{"us"})
}

// TestStaleRouteNeverPlacesHAApp (branch review R1 P1, stopping rule 2
// option 3): nothing deletes a purged app's routes, so a legacy fleet/pi
// route left by a purged plain haapp names the born-HA haapp recreated
// under that name. appPlacement (effectivePlacement) answers "" for it, so
// its instance and its sidecar are born HA in us, pool ha, not placed on
// the fleet. Control: a plain legacy app with the same kind of route still
// inherits fleet/pi at both doors.
//
// The mutation that makes it fail: drop the haPool check in
// effectivePlacement; haapp's placement reads fleet/pi and both creates
// land on the fleet, not HA.
func TestStaleRouteNeverPlacesHAApp(t *testing.T) {
	w := haEnableWorld(t, "us", nil)
	ctx := context.Background()
	// The console's own registry handle (no second connection).
	cached, err := openRegistry(w.srv.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	reg := cached.(*registry.Registry)
	if _, err := reg.CreateFleet(registry.Fleet{Name: "pi", Account: "bab", Bucket: "pi-data"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, app := range []string{"haapp", "legacy"} {
		if _, err := w.st.CreateAppIn(OpsAccountID, app, "paul@keymail.dev", now); err != nil {
			t.Fatal(err)
		}
		if err := reg.Upsert(registry.Route{Host: app + ".example.com", Kind: "instance", App: app, Account: "bab", Region: "fleet/pi"}); err != nil {
			t.Fatal(err)
		}
	}
	// The plain haapp is purged; its route stays. The name comes back born HA.
	if err := w.st.TrashAppRow(OpsAccountID, "haapp", now); err != nil {
		t.Fatal(err)
	}
	if err := w.st.PurgeAppRow(OpsAccountID, "haapp"); err != nil {
		t.Fatal(err)
	}
	w.haApp(t, "haapp", "us")
	if rt, err := reg.Get("haapp.example.com"); err != nil || rt == nil || rt.Region != "fleet/pi" {
		t.Fatalf("fixture: the stale route = %+v %v, want fleet/pi", rt, err)
	}
	acct := &Account{ID: OpsAccountID, Sqid: "bab"}
	for app, want := range map[string]string{"haapp": "", "legacy": "fleet/pi"} {
		if got, err := w.srv.appPlacement(reg, acct, app); err != nil || got != want {
			t.Errorf("appPlacement(%s) = %q %v, want %q", app, got, err, want)
		}
	}

	// The instance door.
	code, res := w.enable(t, "haapp", `{}`)
	wantBody(t, "haapp enable", code, res, "ha", []string{"us"})
	if code, res := w.enable(t, "legacy", `{}`); code != http.StatusOK {
		t.Fatalf("legacy enable = %d %v", code, res)
	}
	// The legacy control creates land on fleet pi, out of the leftover
	// rail's sight: the shared data-transfer rule (H3-M6) admits them only
	// under an active history that examined pi.
	forceHostsState(t, w.srv, provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"region:us", "fleet:pi"}})
	create := func(app string) *provision.Record {
		t.Helper()
		host := haEnableHost(app)
		if code, _, out := rawReq(t, http.MethodPost, instancesURL(w.consoleFixture, "bab", app), w.token,
			fmt.Sprintf(`{"host":%q}`, host)); code != http.StatusCreated {
			t.Fatalf("%s instance create = %d %s, want 201", app, code, out)
		}
		rec, err := provision.GetRecord(ctx, w.evidence, "bab", app, host)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	if rec := create("haapp"); !rec.HA || rec.Pool != "ha" || rec.Region != "us" {
		t.Errorf("haapp record = %+v, want HA in pool ha at us", rec)
	}
	if rec := create("legacy"); rec.HA || rec.Region != "fleet/pi" {
		t.Errorf("control: legacy record = %+v, want legacy at fleet/pi", rec)
	}

	// The sidecar door.
	for app, pool := range map[string]string{"haapp": "ha", "legacy": ""} {
		sm := titoSidecarManifest()
		sm.App, sm.Pool, sm.Regions = app, pool, nil
		enableSidecars(t, w.consoleFixture, app, sm)
	}
	sidecar := func(app, body string) *provision.SidecarRecord {
		t.Helper()
		if code, _, out := rawReq(t, http.MethodPost, sidecarsURL(w.consoleFixture, "bab", app), w.token, body); code != http.StatusCreated {
			t.Fatalf("%s sidecar create = %d %s, want 201", app, code, out)
		}
		rec, err := provision.GetSidecarRecord(ctx, w.evidence, "bab", app, "bot")
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	if rec := sidecar("haapp", `{"name":"bot","region":"us"}`); !rec.HA || rec.Pool != "ha" || rec.Region != "us" {
		t.Errorf("haapp sidecar record = %+v, want HA in pool ha at us", rec)
	}
	if rec := sidecar("legacy", `{"name":"bot"}`); rec.HA || rec.Region != "fleet/pi" {
		t.Errorf("control: legacy sidecar record = %+v, want legacy at fleet/pi", rec)
	}
}
