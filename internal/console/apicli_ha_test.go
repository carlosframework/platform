package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/svcrole"
)

// haRegionOpts are haRegionFixture's choices. The zero value is the G6
// world: home ie, HA region us with the scoped pool "ha", CONSOLE_HA_POOL_ACCOUNTS
// empty (nobody), ie, uk and us boxes published, and the hostname history
// active, so the region switch is on.
type haRegionOpts struct {
	// Accounts is CONSOLE_HA_POOL_ACCOUNTS; nil names nobody.
	Accounts []string
	// Region is the HA region: CONSOLE_HA_REGIONS {Region} and
	// haPoolRaw(Region, true). "" is "us". "ie" (the home) is the
	// picker-absent world when Edges publishes only the home box.
	Region string
	// Edges, when not nil, replaces the published edges files (box name to
	// body). The default is ie-box, uk-box and us-box, all eligible.
	Edges map[string]string
	// HistoryInactive leaves the hostname history inactive, so the region
	// switch is off and an explicit region is ignored (every create lands
	// on the home). The place door's tests need this.
	HistoryInactive bool
	// Tweak edits the Config after the fixture's own settings, before
	// NewServer parses the HA config.
	Tweak func(*Config)
}

// haRegionWorld is haRegionFixture's world: the console fixture, paul's
// (the bab owner's) CLI token, and the region the world's control created
// its app in.
type haRegionWorld struct {
	*consoleFixture
	token string
	// ownFleet is a fleet of bab the history examined; foreignFleet is
	// another account's.
	ownFleet, foreignFleet string
}

// usEligible is ukEligible placed in us.
var usEligible = edgeJSON("us-box", "1.2.3.6", "us-east-1", "us", eligibleBox)

// haRegionFixture builds the world an HA app create runs in (Task 2;
// Tasks 4 and 6 reuse it). Its first act is its own success control: a
// plain create with an explicit region in the HA region answers 200 with
// that region (with the history inactive the switch is off, so the
// control lands on the home, ie). A refusal test on this world therefore
// never tests an earlier refusal by accident.
func haRegionFixture(t *testing.T, o haRegionOpts) *haRegionWorld {
	t.Helper()
	region := o.Region
	if region == "" {
		region = "us"
	}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{Tweak: func(c *Config) {
		c.HomeRegion = "ie"
		c.HARegions = []string{region}
		c.HACapacityConfig = haPoolRaw(region, true)
		c.HAPoolAccounts = o.Accounts
		// The enable door (Tasks 4 and 6) answers 503 without it.
		c.AppsDomain = "apps.example.test"
		if o.Tweak != nil {
			o.Tweak(c)
		}
	}})
	fx.srv.cfg.AppRegions, fx.srv.cfg.SecretsPub = true, testKeyPub
	w := &haRegionWorld{consoleFixture: fx, token: cliToken(t, fx, "paul@keymail.dev", "code-ha-region"),
		ownFleet: "pi", foreignFleet: "far"}
	reg := openTestReg(t, fx)
	for name, acct := range map[string]string{w.ownFleet: "bab", w.foreignFleet: "cdef"} {
		if _, err := reg.CreateFleet(registry.Fleet{Name: name, Account: acct, Bucket: name + "-data"}); err != nil {
			t.Fatal(err)
		}
	}
	edges := o.Edges
	if edges == nil {
		edges = map[string]string{"ie-box": homeBox, "uk-box": ukEligible, "us-box": usEligible}
	}
	setEdges(t, fx, edges)
	if !o.HistoryInactive {
		historyActive(fx.srv)
		// historyActive examines regions only; the world's own fleet is
		// examined too, so a placed create meets the HA rule, not S4.
		fx.srv.hosts.mu.Lock()
		fx.srv.hosts.state.Examined = append(slices.Clone(fx.srv.hosts.state.Examined), "fleet:"+w.ownFleet)
		fx.srv.hosts.mu.Unlock()
	}
	want := region
	if o.HistoryInactive {
		want = "ie"
	}
	status, res := postJSON(t, newAppURL(fx), map[string]any{"name": "control", "region": region}, w.token)
	if status != http.StatusOK || res["region"] != want {
		t.Fatalf("world control: plain create in %s = %d %v, want 200 region %s", region, status, res, want)
	}
	if _, ok := res["ha_pool"]; ok {
		t.Fatalf("world control: a plain create answered ha_pool: %v", res)
	}
	return w
}

// haAllow is what one refusal may do, each entry named by the test that
// grants it. The zero value is nothing at all.
type haAllow struct {
	// Ops is the exact multiset of witnessed bucket operations ("op key",
	// e.g. "list apps/bab/adopted/") the request must make: every one,
	// each as often as listed, and no other. A refusal that by design
	// follows the claim's own reads lists them here.
	Ops []string
	// Changed is the bucket keys whose bytes may differ afterwards: a
	// write the test itself injects, never one of the request's own.
	Changed []string
}

// The bucket reads a create makes before the claim can refuse it, each
// exactly as the door makes it (traced, Task 2 fix round 2). A refusal
// that by design comes after them names the ones it makes in haAllow.Ops.
//
// haRegionCheckOps is newAppRegionReq's explicit-region validation
// (validateExplicitRegion's readExplicitGate): placements lists the edges
// files, then liveEdges lists them again with the box reports.
func haRegionCheckOps() []string {
	return []string{"list control/edges/", "list control/edges/", "listmod status/boxes/"}
}

// haPlanCapOps is checkCreateApp's instance count for name (the plan cap).
func haPlanCapOps(name string) []string {
	return []string{"list apps/bab/" + name + "/instances/"}
}

// haClaimPrefixOps is claimNamePrefixes for name in the ops account bab:
// the account's prefix, then the legacy unqualified one.
func haClaimPrefixOps(name string) []string {
	return []string{"list apps/bab/" + name + "/", "list apps/" + name + "/"}
}

// refused runs req, a create of name the test expects refused, and proves
// it changed nothing: before it, name gets an earlier app's policy object
// (the object createClaimAppRow clears before its insert), and after it
// the request's witnessed bucket operations (puts and deletes whether or
// not they succeeded, and every listing) must be exactly allow.Ops; every
// bucket object's bytes, but for allow.Changed, and every console database
// table must be as they were; the seeded policy must still be there; and
// name has no row.
func (w *haRegionWorld) refused(t *testing.T, name string, allow haAllow, req func() (int, map[string]any)) (int, map[string]any) {
	t.Helper()
	w.seedPolicy(t, name)
	bucket, db := w.bucketSnap(t), w.dbSnap(t)
	var mu sync.Mutex
	var ops []string
	ds := w.rel.(*deletableStore)
	ds.setOpWitness(func(op, key string) {
		mu.Lock()
		defer mu.Unlock()
		ops = append(ops, op+" "+key)
	})
	status, res := req()
	ds.setOpWitness(nil)
	mu.Lock()
	defer mu.Unlock()
	got, want := slices.Sorted(slices.Values(ops)), slices.Sorted(slices.Values(allow.Ops))
	if !slices.Equal(got, want) {
		t.Errorf("%s: the refused request's bucket operations = %v, want exactly %v", name, got, want)
	}
	after := w.bucketSnap(t)
	for _, k := range allow.Changed {
		delete(after, k)
	}
	before := maps.Clone(bucket)
	for _, k := range allow.Changed {
		delete(before, k)
	}
	if !maps.Equal(after, before) {
		t.Errorf("%s: the bucket changed: %v", name, mapDiff(before, after))
	}
	if !w.policyPresent(t, name) {
		t.Errorf("%s: the refused request cleared the earlier policy", name)
	}
	if got := w.dbSnap(t); !maps.Equal(got, db) {
		t.Errorf("%s: the console database changed: %v", name, mapDiff(db, got))
	}
	if has, err := w.st.HasAppIn(OpsAccountID, name); err != nil || has {
		t.Errorf("%s: HasAppIn = %v %v, want no row", name, has, err)
	}
	return status, res
}

// seedPolicy puts an earlier app's policy object at name's policy key,
// as a purged app of that name leaves one.
func (w *haRegionWorld) seedPolicy(t *testing.T, name string) {
	t.Helper()
	under, key := w.rel.(*deletableStore).Store, apppolicy.Key("bab", name)
	etag := ""
	if _, cur, err := under.Get(context.Background(), key); err == nil {
		etag = cur
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err := under.Put(context.Background(), key, []byte(`{"seeded":"`+name+`"}`), etag); err != nil {
		t.Fatal(err)
	}
}

func (w *haRegionWorld) policyPresent(t *testing.T, name string) bool {
	t.Helper()
	_, _, err := w.rel.(*deletableStore).Store.Get(context.Background(), apppolicy.Key("bab", name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// bucketSnap is every bucket object's key and a hash of its bytes, read
// beneath the op witness.
func (w *haRegionWorld) bucketSnap(t *testing.T) map[string]string {
	t.Helper()
	under := w.rel.(*deletableStore).Store
	keys, err := under.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		b, _, err := under.Get(context.Background(), k)
		if err != nil {
			t.Fatal(err)
		}
		out[k] = fmt.Sprintf("%x", sha256.Sum256(b))
	}
	return out
}

// dbSnap is every console database table's rows, one hash per table.
func (w *haRegionWorld) dbSnap(t *testing.T) map[string]string {
	t.Helper()
	tables, err := w.st.db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var n string
		if err := tables.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	tables.Close()
	out := make(map[string]string, len(names))
	for _, n := range names {
		rows, err := w.st.db.Query(`SELECT * FROM "` + n + `"`)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := rows.Columns()
		var lines []string
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			lines = append(lines, fmt.Sprintf("%q", vals))
		}
		rows.Close()
		slices.Sort(lines)
		out[n] = fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(lines, "\n"))))
	}
	return out
}

// mapDiff names the keys whose values differ between a and b.
func mapDiff(a, b map[string]string) []string {
	var d []string
	for k, v := range a {
		if b[k] != v {
			d = append(d, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			d = append(d, k)
		}
	}
	slices.Sort(d)
	return d
}

// wantHARefusal asserts a JSON refusal: status, message and (when not "")
// the machine code.
func wantHARefusal(t *testing.T, what string, status int, res map[string]any, wantStatus int, msg, code string) {
	t.Helper()
	gotCode, _ := res["code"].(string)
	if status != wantStatus || errOf(res) != msg || gotCode != code {
		t.Errorf("%s = %d %v, want %d %q code %q", what, status, res, wantStatus, msg, code)
	}
}

// TestAPICreateAppHA: "ha": true at the API create door (G6 Task 2). Every
// refusal changes nothing (refused); each has a passing control in the
// same world.
func TestAPICreateAppHA(t *testing.T) {
	w := haRegionFixture(t, haRegionOpts{Accounts: []string{"bab"}})
	srv := w.srv
	post := func(token string, body map[string]any) (int, map[string]any) {
		return postJSON(t, newAppURL(w.consoleFixture), body, token)
	}

	t.Run("a person in an HA region", func(t *testing.T) {
		status, res := post(w.token, map[string]any{"name": "shop", "region": "us", "ha": true})
		if status != http.StatusOK || res["region"] != "us" || res["ha_pool"] != "ha" ||
			res["ha_status"] != fmt.Sprintf(haCopyStatus, srv.offlinePlace("us")) {
			t.Fatalf("HA create = %d %v", status, res)
		}
		if pool, region, err := w.st.AppHAPool(context.Background(), OpsAccountID, "shop"); err != nil || pool != "ha" || region != "us" {
			t.Fatalf("AppHAPool = %q %q %v, want ha us", pool, region, err)
		}
	})

	t.Run("a service credential", func(t *testing.T) {
		svc := serviceToken(t, w.st, OpsAccountID, "hub", "", svcrole.Publish)
		// A credential's first use stamps cli_tokens (authentication's
		// bookkeeping, before any door runs); a read uses it first, so the
		// refusal below is measured alone, as the person's token is after
		// the world's control.
		if code, _, out := rawReq(t, http.MethodGet, w.ts.URL+"/api/cli/apps", svc, ""); code != http.StatusOK {
			t.Fatalf("service warm-up = %d %s", code, out)
		}
		status, res := w.refused(t, "svcha", haAllow{}, func() (int, map[string]any) {
			return post(svc, map[string]any{"name": "svcha", "region": "us", "ha": true})
		})
		wantHARefusal(t, "service ha", status, res, http.StatusForbidden, haCopyNotAllowed, haPoolNotAllowedCode)
		// Control: the same credential without ha creates a plain app, and
		// clears the seeded policy a late refusal would have cleared too.
		status, res = post(svc, map[string]any{"name": "svcha", "region": "us"})
		if status != http.StatusOK {
			t.Fatalf("service plain = %d %v, want 200", status, res)
		}
		if w.policyPresent(t, "svcha") {
			t.Fatal("control: the create left the earlier policy; the seed is not one the claim clears")
		}
		if _, ok := res["ha_pool"]; ok {
			t.Fatalf("service plain answered ha_pool: %v", res)
		}
	})

	t.Run("no region", func(t *testing.T) {
		for _, body := range []map[string]any{
			{"name": "noregion", "ha": true},
			{"name": "noregion", "region": "  ", "ha": true},
			{"name": "noregion", "region": autoRegion, "ha": true},
		} {
			status, res := w.refused(t, "noregion", haAllow{}, func() (int, map[string]any) { return post(w.token, body) })
			wantHARefusal(t, fmt.Sprintf("ha %v", body), status, res, http.StatusBadRequest, haCopyNeedsRegion, "")
		}
		// Control: the same create naming us is (a).
	})

	t.Run("a region that is not HA", func(t *testing.T) {
		for _, c := range []struct{ region, code string }{{"ie", ""}, {"uk", "uk"}} {
			status, res := w.refused(t, "notha", haAllow{}, func() (int, map[string]any) {
				return post(w.token, map[string]any{"name": "notha", "region": c.region, "ha": true})
			})
			wantHARefusal(t, "ha in "+c.region, status, res, http.StatusBadRequest, fmt.Sprintf(haCopyRegion, srv.offlinePlace(c.code)), "")
		}
		// Control: the same create in us is (a); a plain create in ie or
		// uk is the world's control's shape.
	})

	t.Run("a placement", func(t *testing.T) {
		place := "fleet/" + w.ownFleet
		status, res := w.refused(t, "placed", haAllow{}, func() (int, map[string]any) {
			return post(w.token, map[string]any{"name": "placed", "region": "us", "place": place, "ha": true})
		})
		wantHARefusal(t, "ha with place", status, res, http.StatusBadRequest, fmt.Sprintf(haCopyRegion, place), "")
		// A foreign fleet keeps its byte-identical 404, first.
		w.refused(t, "placed", haAllow{}, func() (int, map[string]any) {
			code, _, body := rawReq(t, http.MethodPost, newAppURL(w.consoleFixture), w.token,
				`{"name":"placed","region":"us","place":"fleet/`+w.foreignFleet+`","ha":true}`)
			if code != http.StatusNotFound {
				t.Errorf("ha with a foreign fleet = %d %s, want 404", code, body)
			}
			return code, nil
		})
		// Control: the same placed create without ha.
		status, res = post(w.token, map[string]any{"name": "placed", "region": "us", "place": place})
		if status != http.StatusOK || res["placement"] != place {
			t.Fatalf("plain placed create = %d %v, want 200 placement %s", status, res, place)
		}
	})

	t.Run("adopting existing objects", func(t *testing.T) {
		if _, err := w.rel.Put(context.Background(), "apps/bab/adopted/releases/v1.json", []byte(`{}`), ""); err != nil {
			t.Fatal(err)
		}
		// This refusal follows the claim's prefix check by design (it needs
		// its answer), so it makes exactly that check and the door's reads
		// before it, and writes nothing.
		allow := haAllow{Ops: slices.Concat(haRegionCheckOps(), haPlanCapOps("adopted"), haClaimPrefixOps("adopted"))}
		status, res := w.refused(t, "adopted", allow, func() (int, map[string]any) {
			return post(w.token, map[string]any{"name": "adopted", "region": "us", "ha": true})
		})
		if status != http.StatusConflict || errOf(res) != "that name is taken" {
			t.Errorf("ha adoption = %d %v, want 409 that name is taken", status, res)
		}
		// Control: the owner's adoption without ha is unchanged.
		status, res = post(w.token, map[string]any{"name": "adopted", "region": "us"})
		if status != http.StatusOK {
			t.Fatalf("plain adoption = %d %v, want 200", status, res)
		}
		if pool, _, _ := w.st.AppHAPool(context.Background(), OpsAccountID, "adopted"); pool != "" {
			t.Fatalf("plain adoption stored pool %q", pool)
		}
	})
}

// TestAPICreateAppHAUnlisted: an account not on CONSOLE_HA_POOL_ACCOUNTS
// is refused with the machine code, and its plain creates are untouched.
func TestAPICreateAppHAUnlisted(t *testing.T) {
	w := haRegionFixture(t, haRegionOpts{Accounts: []string{"cdef"}})
	status, res := w.refused(t, "shop", haAllow{}, func() (int, map[string]any) {
		return postJSON(t, newAppURL(w.consoleFixture), map[string]any{"name": "shop", "region": "us", "ha": true}, w.token)
	})
	wantHARefusal(t, "unlisted ha", status, res, http.StatusForbidden, haCopyNotAllowed, haPoolNotAllowedCode)
	// Control: the same person's plain create, with no ha_pool in the body.
	status, res = postJSON(t, newAppURL(w.consoleFixture), map[string]any{"name": "shop", "region": "us"}, w.token)
	if status != http.StatusOK {
		t.Fatalf("unlisted plain = %d %v, want 200", status, res)
	}
	for _, k := range []string{"ha_pool", "ha_status"} {
		if _, ok := res[k]; ok {
			t.Fatalf("unlisted plain answered %s: %v", k, res)
		}
	}
}

// TestAPICreateAppHABrokenConfig: with CONSOLE_HA_REGIONS set and no
// capacity config the HA config is broken, so no region is HA-scoped and
// an HA create is refused (Review Focus 5); a plain create (the world's
// control) is untouched.
func TestAPICreateAppHABrokenConfig(t *testing.T) {
	w := haRegionFixture(t, haRegionOpts{Accounts: []string{"bab"}, Tweak: func(c *Config) { c.HACapacityConfig = "" }})
	if !w.srv.haPoolsBroken {
		t.Fatal("fixture: the HA config is not broken")
	}
	status, res := w.refused(t, "shop", haAllow{}, func() (int, map[string]any) {
		return postJSON(t, newAppURL(w.consoleFixture), map[string]any{"name": "shop", "region": "us", "ha": true}, w.token)
	})
	wantHARefusal(t, "broken ha", status, res, http.StatusBadRequest, fmt.Sprintf(haCopyRegion, w.srv.offlinePlace("us")), "")
}

// TestAPICreateAppHASwitchOff: with the region switch off every create
// lands on the home, so an HA create naming another region is refused even
// though that region has an HA pool: the row would get the pool and the
// home. The world's control (a plain create naming us) lands on ie.
func TestAPICreateAppHASwitchOff(t *testing.T) {
	w := haRegionFixture(t, haRegionOpts{Accounts: []string{"bab"}, HistoryInactive: true})
	status, res := w.refused(t, "shop", haAllow{}, func() (int, map[string]any) {
		return postJSON(t, newAppURL(w.consoleFixture), map[string]any{"name": "shop", "region": "us", "ha": true}, w.token)
	})
	wantHARefusal(t, "ha in us, switch off", status, res, http.StatusBadRequest, fmt.Sprintf(haCopyRegion, w.srv.offlinePlace("us")), "")
}

// TestAPICreateAppHAHomeRegion (Review Focus 1, dev's shape): the home is
// the HA region and the only box. An HA create naming the home stores
// pool ha at region "", with the switch on or off.
func TestAPICreateAppHAHomeRegion(t *testing.T) {
	for _, inactive := range []bool{false, true} {
		w := haRegionFixture(t, haRegionOpts{Accounts: []string{"bab"}, Region: "ie", HistoryInactive: inactive,
			Edges: map[string]string{"ie-box": homeBox}})
		status, res := postJSON(t, newAppURL(w.consoleFixture), map[string]any{"name": "shop", "region": "ie", "ha": true}, w.token)
		if status != http.StatusOK || res["region"] != "ie" || res["ha_pool"] != "ha" ||
			res["ha_status"] != fmt.Sprintf(haCopyStatus, w.srv.offlinePlace("")) {
			t.Fatalf("history inactive %v: HA create at home = %d %v", inactive, status, res)
		}
		if pool, region, err := w.st.AppHAPool(context.Background(), OpsAccountID, "shop"); err != nil || pool != "ha" || region != "" {
			t.Fatalf("history inactive %v: AppHAPool = %q %q %v, want ha \"\"", inactive, pool, region, err)
		}
	}
}

// TestAPICreateAppHARegionBinding: the pool is written only at the region
// the HA checks admitted. The hostname history invalidated after the door's
// checks turns the region switch off before the claim resolves the region,
// which would land the app on the home: the create fails and writes no row.
// Control: the same create with no invalidation is (a); a retry after it
// meets the door's own switch-off refusal.
func TestAPICreateAppHARegionBinding(t *testing.T) {
	w := haRegionFixture(t, haRegionOpts{Accounts: []string{"bab"}})
	fired := false
	w.srv.beforeClaimRegion = func() {
		if fired {
			return
		}
		fired = true
		if err := w.srv.invalidateHosts(context.Background(), "test: a breach between the HA checks and the region"); err != nil {
			t.Error(err)
		}
		if w.srv.appRegionsOn() {
			t.Error("fixture: the region switch is still on after the invalidation")
		}
	}
	post := func() (int, map[string]any) {
		return postJSON(t, newAppURL(w.consoleFixture), map[string]any{"name": "shop", "region": "us", "ha": true}, w.token)
	}
	// The binding refusal comes after every read the claim makes before its
	// insert, and the seam itself writes the invalidated mode: those, and
	// nothing else. The seeded policy must survive (the clear comes after).
	allow := haAllow{
		Ops:     slices.Concat(haRegionCheckOps(), haPlanCapOps("shop"), haClaimPrefixOps("shop"), []string{"put " + provision.HostsModeKey}),
		Changed: []string{provision.HostsModeKey},
	}
	status, res := w.refused(t, "shop", allow, post)
	if !fired {
		t.Fatal("the seam did not run")
	}
	if status != http.StatusServiceUnavailable || errOf(res) != msgAppRegionsPending {
		t.Errorf("HA create across an invalidation = %d %v, want 503 %q", status, res, msgAppRegionsPending)
	}
	if pool, region, err := w.st.AppHAPool(context.Background(), OpsAccountID, "shop"); err != nil || pool != "" || region != "" {
		t.Errorf("AppHAPool = %q %q %v, want no live row", pool, region, err)
	}
	// The retry meets the door's own switch-off refusal, before any read.
	status, res = w.refused(t, "shop", haAllow{}, post)
	wantHARefusal(t, "retry, switch off", status, res, http.StatusBadRequest, fmt.Sprintf(haCopyRegion, w.srv.offlinePlace("us")), "")
}

// TestHACreateRefusalLogNamesTheApp (branch review R1, Fable P3-1): the
// pool gate's journal line at app create names the app it refused.
func TestHACreateRefusalLogNamesTheApp(t *testing.T) {
	w := haRegionFixture(t, haRegionOpts{Accounts: []string{"cdef"}})
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })
	status, res := postJSON(t, newAppURL(w.consoleFixture), map[string]any{"name": "shop", "region": "us", "ha": true}, w.token)
	log.SetOutput(prev)
	wantHARefusal(t, "unlisted ha", status, res, http.StatusForbidden, haCopyNotAllowed, haPoolNotAllowedCode)
	if want := "app create bab/shop: pool ha refused"; !strings.Contains(buf.String(), want) {
		t.Errorf("the refusal's journal line does not name the app: want %q in\n%s", want, buf.String())
	}
}

// TestClaimTemporaryHARefused (branch review R1, Fable P3-4): a claim
// asking for a temporary app born HA is refused before anything is read
// or written. haRegion is the home, where a temporary claim lands, so
// without the refusal the claim would pass its region binding and the
// temporary insert would drop the pool silently. Control: the same
// temporary claim without HA creates the app, with no pool.
func TestClaimTemporaryHARefused(t *testing.T) {
	w := haRegionFixture(t, haRegionOpts{Accounts: []string{"bab"}})
	acct := opsAccount(t, w.consoleFixture)
	ctx, name, expires := context.Background(), "tmp-docs", time.Now().Add(time.Hour)
	var got claimOutcome
	w.refused(t, name, haAllow{}, func() (int, map[string]any) {
		got, _, _ = w.srv.claimAppWith(ctx, acct, name, "paul@keymail.dev", "", false, regionReq{haPool: "ha"}, expires)
		return 0, nil
	})
	if got != claimCreateFailed {
		t.Errorf("temporary HA claim = %v, want claimCreateFailed", got)
	}
	// Control: the same claim without HA.
	if got, _, _ := w.srv.claimAppWith(ctx, acct, name, "paul@keymail.dev", "", false, regionReq{}, expires); got != claimOK {
		t.Fatalf("control: temporary claim = %v, want claimOK", got)
	}
	if has, err := w.st.HasAppIn(OpsAccountID, name); err != nil || !has {
		t.Fatalf("control: HasAppIn = %v %v, want the row", has, err)
	}
	if pool, _, err := w.st.AppHAPool(ctx, OpsAccountID, name); err != nil || pool != "" {
		t.Fatalf("control: AppHAPool = %q %v, want none", pool, err)
	}
}
