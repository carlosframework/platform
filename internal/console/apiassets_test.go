package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The asset doors (apiassets.go): the asset generation drawn at every record
// create, the PATCH door's on/off opt-out, the purge door, the status door,
// and the ship door's backfill for records created before generations
// existed (edge asset cache design §3.2, §6).

// eac15Text is the approved copy row EAC-15.
const eac15Text = "assets must be on or off."

var assetGenRE = regexp.MustCompile(`^[0-9a-f]{16}$`)

const assetsApp = "shop"

// assetsFixture is the console with account abc (id 2), owned by the
// fixture's signed-in person, holding app shop with instances enabled under
// example.com, and that person's CLI token.
func assetsFixture(t *testing.T, code string) (*consoleFixture, string) {
	t.Helper()
	// A secrets key, so NewServer's startup line about a missing one
	// (logRegionConfig) does not run in every asset test's output.
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, Tweak: func(cfg *Config) {
		cfg.SecretsPub, _ = mustTestSecretsKey()
	}})
	liftShipBudget(fx)
	now := time.Now()
	if err := fx.st.CreateAccount(shipAssetsAccountID, shipAssetsAccount, "Shop", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(shipAssetsAccountID, assetsApp, "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(context.Background(), fx.rel, shipAssetsAccount, assetsApp, provision.Manifest{
		Schema: 1, App: assetsApp, Domain: "example.com", Channel: "stable", Regions: []string{"ie"},
	}); err != nil {
		t.Fatal(err)
	}
	return fx, cliToken(t, fx, "paul@keymail.dev", code)
}

// putAssetRecord writes an instance record of abc/shop straight to the store,
// the shape a record created before asset generations existed has when gen
// is empty.
func putAssetRecord(t *testing.T, fx *consoleFixture, host, gen string) {
	t.Helper()
	rec := provision.Record{
		Schema: 1, Host: host, Slug: strings.SplitN(host, ".", 2)[0], App: assetsApp, Account: shipAssetsAccount,
		Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC(), CreatedBy: "paul@keymail.dev", AssetGen: gen,
	}
	if err := provision.CreateRecord(context.Background(), fx.rel, rec); err != nil {
		t.Fatal(err)
	}
}

func assetRecord(t *testing.T, fx *consoleFixture, host string) *provision.Record {
	t.Helper()
	rec, err := provision.GetRecord(context.Background(), fx.rel, shipAssetsAccount, assetsApp, host)
	if err != nil {
		t.Fatalf("record %s: %v", host, err)
	}
	return rec
}

func assetsURL(fx *consoleFixture) string {
	return fx.ts.URL + "/api/cli/apps/" + shipAssetsAccount + "/" + assetsApp + "/assets"
}

// assetFailStore fails every Put to one key while failKey names it: the
// half-applied purge and the half-applied backfill, without a broken bucket.
type assetFailStore struct {
	release.Store
	mu      sync.Mutex
	failKey string
}

func (f *assetFailStore) fail(key string) {
	f.mu.Lock()
	f.failKey = key
	f.mu.Unlock()
}

func (f *assetFailStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	f.mu.Lock()
	fail := f.failKey != "" && key == f.failKey
	f.mu.Unlock()
	if fail {
		return "", errors.New("assetFailStore: bucket unavailable")
	}
	return f.Store.Put(ctx, key, body, ifMatch)
}

// DeleteIfMatch passes the conditional delete through, as every production
// store offers it (the image key state's delete, apiimages.go).
func (f *assetFailStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	return release.DeleteIfMatch(ctx, f.Store, key, etag)
}

func failRecords(fx *consoleFixture) *assetFailStore {
	fs := &assetFailStore{Store: fx.rel}
	fx.srv.cfg.Releases = fs
	return fs
}

func assetEventDetails(t *testing.T, fx *consoleFixture, action string) []string {
	t.Helper()
	events, err := fx.st.Events(shipAssetsAccountID, assetsApp, 50)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range events {
		if e.Action == action {
			out = append(out, e.Detail)
		}
	}
	return out
}

// ---- minting at create ------------------------------------------------------

// TestInstanceCreateMintsAssetGen: the create door draws a generation for
// every record it writes, a different one per record.
func TestInstanceCreateMintsAssetGen(t *testing.T) {
	fx, token := assetsFixture(t, "code-assets-create")
	u := fx.ts.URL + "/api/cli/apps/" + shipAssetsAccount + "/" + assetsApp + "/instances"
	gens := map[string]bool{}
	for _, host := range []string{"shop.example.com", "shop-2.example.com"} {
		if status, _, out := rawReq(t, http.MethodPost, u, token, `{"host":"`+host+`","region":"ie"}`); status != http.StatusCreated {
			t.Fatalf("create %s = %d %s", host, status, out)
		}
		gen := assetRecord(t, fx, host).AssetGen
		if !assetGenRE.MatchString(gen) {
			t.Fatalf("%s AssetGen = %q, want 16 lowercase hex", host, gen)
		}
		gens[gen] = true
	}
	if len(gens) != 2 {
		t.Fatalf("two creates drew %d distinct generations", len(gens))
	}
}

// TestInstanceCreateMintsAssetGenForSeed: a --from create writes its own
// record (apiinstanceseed.go), which carries a generation too.
func TestInstanceCreateMintsAssetGenForSeed(t *testing.T) {
	f := newFromFixture(t, 3)
	rec := f.copy(t, fromBody)
	if !assetGenRE.MatchString(rec.AssetGen) {
		t.Fatalf("seeded record AssetGen = %q, want 16 lowercase hex", rec.AssetGen)
	}
}

// TestInstanceCreateMintsAssetGenForImport: an import's reserving record
// (apiinstanceimport.go) carries a generation.
func TestInstanceCreateMintsAssetGenForImport(t *testing.T) {
	f := newImportFixture(t)
	code, out := beginImport(t, f, importHost, importSHA, 4096)
	rec, _ := f.requireBegun(t, code, out, importHost)
	if !assetGenRE.MatchString(rec.AssetGen) {
		t.Fatalf("import record AssetGen = %q, want 16 lowercase hex", rec.AssetGen)
	}
}

// TestInstanceCreateMintsAssetGenForAttach: attaching a first domain writes
// the app's primary record (domainattach.go), which carries a generation.
func TestInstanceCreateMintsAssetGenForAttach(t *testing.T) {
	fx, acct := attachFixture(t)
	shipVersion(t, fx, assetsApp, "v1")
	seedChannel(t, fx, assetsApp, "stable", "v1")
	const host = "shop.example.com"
	if _, ref := fx.srv.attachDomain(context.Background(), testSigninHold(fx.srv), acct, assetsApp, host, "", "", "paul@keymail.dev"); ref != nil {
		t.Fatalf("attach: refused %+v", ref)
	}
	rec, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, assetsApp, host)
	if err != nil {
		t.Fatal(err)
	}
	if !assetGenRE.MatchString(rec.AssetGen) {
		t.Fatalf("attached record AssetGen = %q, want 16 lowercase hex", rec.AssetGen)
	}
}

// ---- the PATCH door's opt-out -----------------------------------------------

// TestAPIInstanceUpdateAssetsRoundTrip: "off" stores false, "on" clears the
// field back to following the release, and anything else is EAC-15 with
// nothing written and nothing announced.
func TestAPIInstanceUpdateAssetsRoundTrip(t *testing.T) {
	fx, token := assetsFixture(t, "code-assets-patch")
	const host = "shop.example.com"
	putAssetRecord(t, fx, host, "0123456789abcdef")
	pu := fx.ts.URL + "/api/cli/apps/" + shipAssetsAccount + "/" + assetsApp + "/instances/" + host
	key := provision.RecordKey(shipAssetsAccount, assetsApp, host)

	before := serial(t, fx)
	status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"assets":"off"}`)
	if status != http.StatusOK {
		t.Fatalf("patch assets off = %d %s", status, out)
	}
	var echoed provision.Record
	if err := json.Unmarshal([]byte(out), &echoed); err != nil {
		t.Fatal(err)
	}
	if echoed.Assets == nil || *echoed.Assets {
		t.Fatalf("echoed assets = %v, want false", echoed.Assets)
	}
	rec := assetRecord(t, fx, host)
	if rec.Assets == nil || *rec.Assets || rec.AssetsOn() {
		t.Fatalf("stored assets = %v, want false", rec.Assets)
	}
	if rec.AssetGen != "0123456789abcdef" {
		t.Fatalf("the opt-out moved the generation: %q", rec.AssetGen)
	}
	if got := serial(t, fx); got != before+1 {
		t.Fatalf("serial after off = %d, want one bump past %d", got, before)
	}

	status, _, out = rawReq(t, http.MethodPatch, pu, token, `{"assets":"on"}`)
	if status != http.StatusOK {
		t.Fatalf("patch assets on = %d %s", status, out)
	}
	if rec := assetRecord(t, fx, host); rec.Assets != nil || !rec.AssetsOn() {
		t.Fatalf("stored assets after on = %v, want absent", rec.Assets)
	}
	raw, _, err := fx.rel.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"assets"`) {
		t.Fatalf("an on record still carries the key: %s", raw)
	}

	for _, bad := range []string{`"maybe"`, `""`, `"ON"`, `"true"`, `true`} {
		before := serial(t, fx)
		status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"assets":`+bad+`}`)
		if bad == `true` {
			// Not a string at all: the JSON decoder's own refusal.
			if status != http.StatusBadRequest {
				t.Fatalf("patch assets %s = %d %s, want 400", bad, status, out)
			}
		} else {
			var body map[string]string
			_ = json.Unmarshal([]byte(out), &body)
			if status != http.StatusBadRequest || body["error"] != eac15Text {
				t.Fatalf("patch assets %s = %d %s, want 400 %q", bad, status, out, eac15Text)
			}
		}
		after, _, err := fx.rel.Get(context.Background(), key)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(raw) {
			t.Fatalf("a refused patch %s wrote:\n%s\nwas\n%s", bad, after, raw)
		}
		if got := serial(t, fx); got != before {
			t.Fatalf("a refused patch %s bumped the serial", bad)
		}
	}
}

// TestAPIInstanceUpdateAuditNamesAssets: the audit line names the field, the
// way it names every field the request carried.
func TestAPIInstanceUpdateAuditNamesAssets(t *testing.T) {
	fx, token := assetsFixture(t, "code-assets-audit")
	const host = "shop.example.com"
	putAssetRecord(t, fx, host, "0123456789abcdef")
	pu := fx.ts.URL + "/api/cli/apps/" + shipAssetsAccount + "/" + assetsApp + "/instances/" + host
	if status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"assets":"off"}`); status != http.StatusOK {
		t.Fatalf("patch = %d %s", status, out)
	}
	details := assetEventDetails(t, fx, "instance-update")
	if len(details) == 0 || details[0] != "updated instance shop.example.com (assets) (cli)" {
		t.Fatalf("instance-update details = %q, want the newest to name assets", details)
	}
	if status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"steering":"","assets":"on"}`); status != http.StatusOK {
		t.Fatalf("patch = %d %s", status, out)
	}
	details = assetEventDetails(t, fx, "instance-update")
	if details[0] != "updated instance shop.example.com (steering, assets) (cli)" {
		t.Fatalf("instance-update detail = %q, want steering and assets", details[0])
	}
}

// ---- the purge door ---------------------------------------------------------

type purgeReply struct {
	Instances []struct {
		Host  string `json:"host"`
		Gen   string `json:"gen"`
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	} `json:"instances"`
	Complete bool `json:"complete"`
}

func postPurge(t *testing.T, fx *consoleFixture, token string) (int, purgeReply, string) {
	t.Helper()
	status, _, out := rawReq(t, http.MethodPost, assetsURL(fx)+"/purge", token, `{}`)
	var r purgeReply
	_ = json.Unmarshal([]byte(out), &r)
	return status, r, out
}

var purgeHosts = []string{"shop.example.com", "shop-2.example.com", "shop-3.example.com"}

// TestPurgeDrawsAFreshGenPerInstance: every record gets a new generation,
// each its own, the reply names each one, the serial moves once and the
// audit has one row naming them.
func TestPurgeDrawsAFreshGenPerInstance(t *testing.T) {
	fx, token := assetsFixture(t, "code-assets-purge")
	old := map[string]string{}
	for i, host := range purgeHosts {
		gen := strings.Repeat(string(rune('a'+i)), 16)
		putAssetRecord(t, fx, host, gen)
		old[host] = gen
	}
	before := serial(t, fx)
	status, r, out := postPurge(t, fx, token)
	if status != http.StatusOK || !r.Complete || len(r.Instances) != 3 {
		t.Fatalf("purge = %d %s, want 200, complete, three instances", status, out)
	}
	seen := map[string]bool{}
	for _, in := range r.Instances {
		rec := assetRecord(t, fx, in.Host)
		if !in.OK || in.Error != "" || in.Gen != rec.AssetGen {
			t.Fatalf("instance %+v, stored %q", in, rec.AssetGen)
		}
		if !assetGenRE.MatchString(in.Gen) || in.Gen == old[in.Host] {
			t.Fatalf("%s generation %q, was %q: want a fresh one", in.Host, in.Gen, old[in.Host])
		}
		seen[in.Gen] = true
	}
	if len(seen) != 3 {
		t.Fatalf("three instances share generations: %+v", r.Instances)
	}
	if got := serial(t, fx); got != before+1 {
		t.Fatalf("serial = %d, want one bump past %d", got, before)
	}
	rows := assetEventDetails(t, fx, "assets-purge")
	if len(rows) != 1 {
		t.Fatalf("assets-purge rows = %q, want one", rows)
	}
	for _, host := range purgeHosts {
		if !strings.Contains(rows[0], host) {
			t.Errorf("audit %q does not name %s", rows[0], host)
		}
	}
}

// TestPurgeReportsPartialAndRetryCompletes: the second record's write fails.
// The reply says the purge is not complete and names it, the others changed,
// and a second purge finishes the job.
func TestPurgeReportsPartialAndRetryCompletes(t *testing.T) {
	fx, token := assetsFixture(t, "code-assets-purge-partial")
	for i, host := range purgeHosts {
		putAssetRecord(t, fx, host, strings.Repeat(string(rune('a'+i)), 16))
	}
	fs := failRecords(fx)
	fs.fail(provision.RecordKey(shipAssetsAccount, assetsApp, purgeHosts[1]))
	status, r, out := postPurge(t, fx, token)
	if status != http.StatusOK || r.Complete || len(r.Instances) != 3 {
		t.Fatalf("partial purge = %d %s, want 200, not complete, three instances", status, out)
	}
	for _, in := range r.Instances {
		rec := assetRecord(t, fx, in.Host)
		switch in.Host {
		case purgeHosts[1]:
			if in.OK || in.Error == "" || in.Gen != "" || rec.AssetGen != "bbbbbbbbbbbbbbbb" {
				t.Fatalf("the failed instance: %+v, stored %q", in, rec.AssetGen)
			}
		default:
			if !in.OK || in.Gen != rec.AssetGen || !assetGenRE.MatchString(in.Gen) {
				t.Fatalf("a written instance: %+v, stored %q", in, rec.AssetGen)
			}
		}
	}
	rows := assetEventDetails(t, fx, "assets-purge")
	if len(rows) != 1 || !strings.Contains(rows[0], purgeHosts[1]) {
		t.Fatalf("assets-purge rows = %q, want one naming %s", rows, purgeHosts[1])
	}

	fs.fail("")
	status, r, out = postPurge(t, fx, token)
	if status != http.StatusOK || !r.Complete {
		t.Fatalf("retried purge = %d %s, want complete", status, out)
	}
	if got := assetRecord(t, fx, purgeHosts[1]).AssetGen; got == "bbbbbbbbbbbbbbbb" || !assetGenRE.MatchString(got) {
		t.Fatalf("after the retry %s holds %q", purgeHosts[1], got)
	}
}

// ---- the ship door's backfill -----------------------------------------------

// TestShipWithAssetsMintsMissingGenerations: records created before
// generations existed get one when a release declaring assets ships; a record
// with one keeps it; a release declaring none mints nothing.
func TestShipWithAssetsMintsMissingGenerations(t *testing.T) {
	fx, token := assetsFixture(t, "code-assets-mint")
	putAssetRecord(t, fx, "shop.example.com", "")
	putAssetRecord(t, fx, "shop-2.example.com", "")
	putAssetRecord(t, fx, "shop-3.example.com", "0123456789abcdef")
	u := fx.ts.URL + "/api/cli/apps/" + shipAssetsAccount + "/" + assetsApp + "/releases"

	if code, out := postShip(t, u, token, []shipPart{metaPart(t, "v1", "binary"), {name: "linux-arm64", body: randomBytes(t, 64)}}); code != http.StatusCreated {
		t.Fatalf("ship without assets = %d %v", code, out)
	}
	if got := assetRecord(t, fx, "shop.example.com").AssetGen; got != "" {
		t.Fatalf("a release declaring no assets minted %q", got)
	}

	code, out := postShip(t, u, token, []shipPart{metaPartAssets(t, "v2", "binary", "/assets/"), {name: "linux-arm64", body: randomBytes(t, 64)}})
	if code != http.StatusCreated {
		t.Fatalf("ship with assets = %d %v", code, out)
	}
	a, b := assetRecord(t, fx, "shop.example.com").AssetGen, assetRecord(t, fx, "shop-2.example.com").AssetGen
	if !assetGenRE.MatchString(a) || !assetGenRE.MatchString(b) || a == b {
		t.Fatalf("minted generations %q and %q, want two distinct ones", a, b)
	}
	if got := assetRecord(t, fx, "shop-3.example.com").AssetGen; got != "0123456789abcdef" {
		t.Fatalf("a record with a generation got %q", got)
	}
}

// TestReshipRetriesAPartlyFailedBackfill: the first ship's backfill fails for
// one record. The release is stored and the door answers 502 naming it;
// shipping the same version again mints it.
func TestReshipRetriesAPartlyFailedBackfill(t *testing.T) {
	fx, token := assetsFixture(t, "code-assets-reship")
	putAssetRecord(t, fx, "shop.example.com", "")
	putAssetRecord(t, fx, "shop-2.example.com", "")
	fs := failRecords(fx)
	fs.fail(provision.RecordKey(shipAssetsAccount, assetsApp, "shop-2.example.com"))
	u := fx.ts.URL + "/api/cli/apps/" + shipAssetsAccount + "/" + assetsApp + "/releases"
	art := shipPart{name: "linux-arm64", body: randomBytes(t, 64)}

	code, out := postShip(t, u, token, []shipPart{metaPartAssets(t, "v1", "binary", "/assets/"), art})
	if code != http.StatusBadGateway {
		t.Fatalf("ship with a failing backfill = %d %v, want 502", code, out)
	}
	if msg, _ := out["error"].(string); !strings.Contains(msg, "shop-2.example.com") || strings.Contains(msg, "shop.example.com,") {
		t.Fatalf("502 = %v, want it to name shop-2.example.com only", out)
	}
	if _, err := release.GetManifest(context.Background(), fx.rel, shipAssetsAccount, assetsApp, "v1"); err != nil {
		t.Fatalf("the release was not stored before the backfill: %v", err)
	}
	first := assetRecord(t, fx, "shop.example.com").AssetGen
	if !assetGenRE.MatchString(first) || assetRecord(t, fx, "shop-2.example.com").AssetGen != "" {
		t.Fatalf("after the failed backfill: %q and %q", first, assetRecord(t, fx, "shop-2.example.com").AssetGen)
	}

	fs.fail("")
	code, out = postShip(t, u, token, []shipPart{metaPartAssets(t, "v1", "binary", "/assets/"), art})
	if code != http.StatusOK {
		t.Fatalf("re-ship = %d %v, want 200", code, out)
	}
	if got := assetRecord(t, fx, "shop-2.example.com").AssetGen; !assetGenRE.MatchString(got) {
		t.Fatalf("the re-ship did not mint shop-2.example.com: %q", got)
	}
	if got := assetRecord(t, fx, "shop.example.com").AssetGen; got != first {
		t.Fatalf("the re-ship replaced a minted generation: %q -> %q", first, got)
	}
}

// TestShipNamesAnUndecodableRecordAsNotMinted: a record that does not decode
// cannot be given a generation. The release is stored, the door answers 502
// naming that host (and only it), and once the record is readable again a
// re-ship of the same version mints it.
func TestShipNamesAnUndecodableRecordAsNotMinted(t *testing.T) {
	fx, token := assetsFixture(t, "code-assets-undecodable")
	ctx := context.Background()
	putAssetRecord(t, fx, "shop.example.com", "")
	bad := provision.RecordKey(shipAssetsAccount, assetsApp, "shop-2.example.com")
	if _, err := fx.rel.Put(ctx, bad, []byte(`{"schema":1,"host":`), ""); err != nil {
		t.Fatal(err)
	}
	u := fx.ts.URL + "/api/cli/apps/" + shipAssetsAccount + "/" + assetsApp + "/releases"
	art := shipPart{name: "linux-arm64", body: randomBytes(t, 64)}

	code, out := postShip(t, u, token, []shipPart{metaPartAssets(t, "v1", "binary", "/assets/"), art})
	if code != http.StatusBadGateway {
		t.Fatalf("ship over an undecodable record = %d %v, want 502", code, out)
	}
	unminted, _ := out["unminted"].([]any)
	if msg, _ := out["error"].(string); !strings.Contains(msg, "shop-2.example.com") || len(unminted) != 1 || unminted[0] != "shop-2.example.com" {
		t.Fatalf("502 = %v, want it to name shop-2.example.com only", out)
	}
	if _, err := release.GetManifest(ctx, fx.rel, shipAssetsAccount, assetsApp, "v1"); err != nil {
		t.Fatalf("the release was not stored: %v", err)
	}
	if got := assetRecord(t, fx, "shop.example.com").AssetGen; !assetGenRE.MatchString(got) {
		t.Fatalf("the readable record was not minted: %q", got)
	}

	if err := fx.rel.Delete(ctx, bad); err != nil {
		t.Fatal(err)
	}
	putAssetRecord(t, fx, "shop-2.example.com", "")
	if code, out := postShip(t, u, token, []shipPart{metaPartAssets(t, "v1", "binary", "/assets/"), art}); code != http.StatusOK {
		t.Fatalf("re-ship = %d %v, want 200", code, out)
	}
	if got := assetRecord(t, fx, "shop-2.example.com").AssetGen; !assetGenRE.MatchString(got) {
		t.Fatalf("the re-ship did not mint the repaired record: %q", got)
	}
}

// ---- the status door --------------------------------------------------------

// TestAssetsStatusJoinsPublishedGeneration: each instance's record
// generation and opt-out, and the folders, generation and at its home
// published in its edges file (readEdgesFiles). The folders are the
// published block's, not the channel head's: v1 declares /assets/ and /img/
// but the home publishes /assets/ alone (it still serves a build that
// declared only that), and shop-2's home publishes no block, so it shows no
// folders at all. Not acceptance: the edges file is built by hand here, not
// written by the box's edgesFilePass; the writer's own publication tests
// cover that shape.
func TestAssetsStatusJoinsPublishedGeneration(t *testing.T) {
	fx, token := assetsFixture(t, "code-assets-status")
	putAssetRecord(t, fx, "shop.example.com", "0123456789abcdef")
	ctx := context.Background()
	off := false
	if err := provision.CreateRecord(ctx, fx.rel, provision.Record{
		Schema: 1, Host: "shop-2.example.com", Slug: "shop-2", App: assetsApp, Account: shipAssetsAccount,
		Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC(), AssetGen: "fedcba9876543210", Assets: &off,
	}); err != nil {
		t.Fatal(err)
	}
	u := fx.ts.URL + "/api/cli/apps/" + shipAssetsAccount + "/" + assetsApp + "/releases"
	if code, out := postShip(t, u, token, []shipPart{metaPartAssets(t, "v1", "binary", "/assets/", "/img/"), {name: "linux-arm64", body: randomBytes(t, 64)}}); code != http.StatusCreated {
		t.Fatalf("ship = %d %v", code, out)
	}
	if err := release.Promote(ctx, fx.rel, fx.priv, shipAssetsAccount, assetsApp, "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	fx.forgetFrame(assetsApp)
	at := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	edges := map[string]any{
		"v": 1, "box": "box-a", "eip": "192.0.2.1", "region": "ie",
		"hosts": map[string]any{
			"shop.example.com":   map[string]any{"role": "home", "assets": map[string]any{"paths": []string{"/assets/"}, "gen": "0123456789abcdef", "at": at.Unix()}},
			"shop-2.example.com": map[string]any{"role": "home"},
		},
	}
	raw, err := json.Marshal(edges)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(ctx, "control/edges/box-a.json", raw, ""); err != nil {
		t.Fatal(err)
	}

	status, _, out := rawReq(t, http.MethodGet, assetsURL(fx), token, "")
	if status != http.StatusOK {
		t.Fatalf("status = %d %s", status, out)
	}
	var reply struct {
		Instances []struct {
			Host         string   `json:"host"`
			Paths        []string `json:"paths"`
			Assets       string   `json:"assets"`
			Gen          string   `json:"gen"`
			PublishedGen string   `json:"published_gen"`
			PublishedAt  string   `json:"published_at"`
		} `json:"instances"`
	}
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatal(err)
	}
	if len(reply.Instances) != 2 {
		t.Fatalf("status = %s, want two instances", out)
	}
	byHost := map[string]int{}
	for i, in := range reply.Instances {
		byHost[in.Host] = i
	}
	one := reply.Instances[byHost["shop.example.com"]]
	if one.Assets != "on" || one.Gen != "0123456789abcdef" || one.PublishedGen != "0123456789abcdef" ||
		one.PublishedAt != at.Format(time.RFC3339) || !samePathList(one.Paths, []string{"/assets/"}) {
		t.Fatalf("shop.example.com = %+v, want the published block's folders [/assets/], not the channel head's", one)
	}
	two := reply.Instances[byHost["shop-2.example.com"]]
	if two.Assets != "off" || two.Gen != "fedcba9876543210" || two.PublishedGen != "" || two.PublishedAt != "" || len(two.Paths) != 0 {
		t.Fatalf("shop-2.example.com = %+v, want no published block and no folders", two)
	}
}

// assetStatusReply is the status door's answer, decoded.
type assetStatusReply struct {
	Instances []struct {
		Host             string   `json:"host"`
		Paths            []string `json:"paths"`
		Assets           string   `json:"assets"`
		Gen              string   `json:"gen"`
		PublishedGen     string   `json:"published_gen"`
		PublishedAt      string   `json:"published_at"`
		PublishedUnknown bool     `json:"published_unknown"`
		Sizes            []int    `json:"sizes"`
		ImageKids        []string `json:"image_kids"`
	} `json:"instances"`
	Truncated bool `json:"truncated"`
}

func getAssetStatus(t *testing.T, fx *consoleFixture, token string) assetStatusReply {
	t.Helper()
	status, _, out := rawReq(t, http.MethodGet, assetsURL(fx), token, "")
	if status != http.StatusOK {
		t.Fatalf("status = %d %s", status, out)
	}
	var reply assetStatusReply
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatal(err)
	}
	return reply
}

// putStatusEdges writes box's edges file with the given host entries.
func putStatusEdges(t *testing.T, fx *consoleFixture, box string, hosts map[string]any) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"v": 1, "box": box, "eip": "192.0.2.1", "region": "ie", "hosts": hosts})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), "control/edges/"+box+".json", raw, ""); err != nil {
		t.Fatal(err)
	}
}

func statusBlock(paths []string, gen string, at time.Time) map[string]any {
	return map[string]any{"paths": paths, "gen": gen, "at": at.Unix()}
}

// TestAssetsStatusReportsTheWinningHomesBlock: where two boxes publish one
// host as home, status reports the block of the entry an edge dials (the
// home map's foldHomes and dialBeats: a route beats an alias, then the higher
// installation stamp, then the first file in key order), including that the
// winner publishes no block at all, and never a losing box's newer block.
// Not acceptance: the edges files are built by hand.
func TestAssetsStatusReportsTheWinningHomesBlock(t *testing.T) {
	const host = "shop.example.com"
	older := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	newer := older.Add(30 * time.Minute)
	cases := []struct {
		name            string
		boxA, boxB      map[string]any // box-a's entry sorts first
		wantGen, wantAt string
		wantPaths       []string
	}{
		{"the higher stamp wins over a newer at",
			map[string]any{"role": "home", "stamp": 1, "assets": statusBlock([]string{"/old/"}, "aaaaaaaaaaaaaaaa", newer)},
			map[string]any{"role": "home", "stamp": 2, "assets": statusBlock([]string{"/assets/"}, "bbbbbbbbbbbbbbbb", older)},
			"bbbbbbbbbbbbbbbb", older.Format(time.RFC3339), []string{"/assets/"}},
		{"a winner with no block publishes none",
			map[string]any{"role": "home", "stamp": 1, "assets": statusBlock([]string{"/assets/"}, "aaaaaaaaaaaaaaaa", newer)},
			map[string]any{"role": "home", "stamp": 2},
			"", "", nil},
		{"a route beats an alias with a higher stamp",
			map[string]any{"role": "home", "assets": statusBlock([]string{"/assets/"}, "aaaaaaaaaaaaaaaa", older)},
			map[string]any{"role": "home", "alias": true, "stamp": 9, "assets": statusBlock([]string{"/img/"}, "bbbbbbbbbbbbbbbb", newer)},
			"aaaaaaaaaaaaaaaa", older.Format(time.RFC3339), []string{"/assets/"}},
		{"equal stamps keep the first file",
			map[string]any{"role": "home", "assets": statusBlock([]string{"/assets/"}, "aaaaaaaaaaaaaaaa", older)},
			map[string]any{"role": "home", "assets": statusBlock([]string{"/img/"}, "bbbbbbbbbbbbbbbb", newer)},
			"aaaaaaaaaaaaaaaa", older.Format(time.RFC3339), []string{"/assets/"}},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx, token := assetsFixture(t, fmt.Sprintf("code-assets-status-winner-%d", i))
			putAssetRecord(t, fx, host, "aaaaaaaaaaaaaaaa")
			putStatusEdges(t, fx, "box-a", map[string]any{host: c.boxA})
			putStatusEdges(t, fx, "box-b", map[string]any{host: c.boxB})
			reply := getAssetStatus(t, fx, token)
			if len(reply.Instances) != 1 {
				t.Fatalf("status = %+v, want one instance", reply)
			}
			in := reply.Instances[0]
			if in.PublishedGen != c.wantGen || in.PublishedAt != c.wantAt || !samePathList(in.Paths, c.wantPaths) {
				t.Fatalf("%s = %+v, want gen %q at %q folders %v", host, in, c.wantGen, c.wantAt, c.wantPaths)
			}
		})
	}
}

// TestAssetsStatusSkipsAHomeNoEdgeCanDial: a box that publishes the host
// at a higher stamp but has neither a public nor a usable private address
// is no dial target, so the edges use the lower-stamped reachable
// publisher, and status reports that publisher's block (#396). The
// election is the edge's own (edgesfile.ElectHomesForEveryReader;
// internal/edge TestStatusElectsTheSameHomeAsTheEdge holds the two
// together). Not acceptance: the edges files are built by hand.
func TestAssetsStatusSkipsAHomeNoEdgeCanDial(t *testing.T) {
	const host = "shop.example.com"
	at := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	fx, token := assetsFixture(t, "code-assets-status-undialable")
	putAssetRecord(t, fx, host, "aaaaaaaaaaaaaaaa")
	putStatusEdges(t, fx, "box-a", map[string]any{host: map[string]any{
		"role": "home", "stamp": 1, "assets": statusBlock([]string{"/assets/"}, "aaaaaaaaaaaaaaaa", at)}})
	raw, err := json.Marshal(map[string]any{"v": 1, "box": "box-b", "eip": "", "region": "ie", "hosts": map[string]any{host: map[string]any{
		"role": "home", "stamp": 9, "assets": statusBlock([]string{"/new/"}, "bbbbbbbbbbbbbbbb", at.Add(time.Hour))}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), "control/edges/box-b.json", raw, ""); err != nil {
		t.Fatal(err)
	}
	reply := getAssetStatus(t, fx, token)
	if len(reply.Instances) != 1 {
		t.Fatalf("status = %+v, want one instance", reply)
	}
	in := reply.Instances[0]
	if in.PublishedUnknown || in.PublishedGen != "aaaaaaaaaaaaaaaa" || in.PublishedAt != at.Format(time.RFC3339) ||
		!samePathList(in.Paths, []string{"/assets/"}) {
		t.Fatalf("%s = %+v, want box-a's block: box-b has nothing an edge can dial", host, in)
	}
}

// TestAssetsStatusIsUnknownWhereEdgesWouldDisagree: a higher-stamped box
// with only a private address is the home for the edges of its own region
// with region HA on, and no target for every other edge, which dials the
// lower-stamped public box. The console is no edge, so it has no single
// home to report for that host and its published columns are unknown; a
// host every edge agrees on, in the same files, is still reported. Not
// acceptance: the edges files are built by hand.
func TestAssetsStatusIsUnknownWhereEdgesWouldDisagree(t *testing.T) {
	at := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	fx, token := assetsFixture(t, "code-assets-status-split")
	putAssetRecord(t, fx, "shop.example.com", "aaaaaaaaaaaaaaaa")
	putAssetRecord(t, fx, "shop-2.example.com", "cccccccccccccccc")
	putStatusEdges(t, fx, "box-a", map[string]any{
		"shop.example.com":   map[string]any{"role": "home", "stamp": 1, "assets": statusBlock([]string{"/assets/"}, "aaaaaaaaaaaaaaaa", at)},
		"shop-2.example.com": map[string]any{"role": "home", "stamp": 1, "assets": statusBlock([]string{"/img/"}, "cccccccccccccccc", at)},
	})
	raw, err := json.Marshal(map[string]any{"v": 1, "box": "box-b", "eip": "", "private_ip": "10.0.1.2", "private_cidr": "10.0.0.0/16",
		"region": "eu-west-1", "placement": "ie", "hosts": map[string]any{"shop.example.com": map[string]any{
			"role": "home", "stamp": 9, "assets": statusBlock([]string{"/new/"}, "bbbbbbbbbbbbbbbb", at.Add(time.Hour))}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), "control/edges/box-b.json", raw, ""); err != nil {
		t.Fatal(err)
	}
	reply := getAssetStatus(t, fx, token)
	if len(reply.Instances) != 2 {
		t.Fatalf("status = %+v, want two instances", reply)
	}
	for _, in := range reply.Instances {
		switch in.Host {
		case "shop.example.com":
			if !in.PublishedUnknown || in.PublishedGen != "" || in.PublishedAt != "" || len(in.Paths) != 0 || in.Gen != "aaaaaaaaaaaaaaaa" {
				t.Errorf("%s = %+v, want unknown published columns and the record's gen", in.Host, in)
			}
		case "shop-2.example.com":
			if in.PublishedUnknown || in.PublishedGen != "cccccccccccccccc" || !samePathList(in.Paths, []string{"/img/"}) {
				t.Errorf("%s = %+v, want box-a's block, which every edge elects", in.Host, in)
			}
		default:
			t.Errorf("unexpected instance %+v", in)
		}
	}
}

// assetEdgesFailStore fails the edges files' read: the listing of the
// prefix when key is "", otherwise every Get of key.
type assetEdgesFailStore struct {
	release.Store
	key string
}

func (f assetEdgesFailStore) List(ctx context.Context, prefix string) ([]string, error) {
	if f.key == "" && prefix == edgesfile.Prefix {
		return nil, errors.New("assetEdgesFailStore: listing unavailable")
	}
	return f.Store.List(ctx, prefix)
}

func (f assetEdgesFailStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if f.key != "" && key == f.key {
		return nil, "", errors.New("assetEdgesFailStore: bucket unavailable")
	}
	return f.Store.Get(ctx, key)
}

// TestStatusShowsUnknownWhenTheEdgesFileCannotBeRead: when the door cannot
// read every edges file, it cannot say which entry wins for any host (an
// unread file may hold the winner), so every instance's published columns
// are unknown (published_unknown, which the CLI prints as EAC-26), never
// "publishes nothing". Each failure separately: an edges file whose GET
// fails, a malformed one, a well-formed one with a host entry that does not
// decode (another host's, which an edge would lose the whole file over),
// and a listing that fails. The control read shows
// the other state: a host whose winning entry publishes no block is known
// and empty ("-" in the CLI), not unknown. The records are still read and
// shown. Not acceptance: the edges files are built by hand.
func TestStatusShowsUnknownWhenTheEdgesFileCannotBeRead(t *testing.T) {
	at := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	const broken = "control/edges/box-b.json"
	cases := []struct {
		name   string
		inject func(t *testing.T, fx *consoleFixture)
	}{
		{"an edges file whose GET fails", func(t *testing.T, fx *consoleFixture) {
			putStatusEdges(t, fx, "box-b", map[string]any{})
			fx.srv.cfg.Releases = assetEdgesFailStore{Store: fx.rel, key: broken}
		}},
		{"a malformed edges file", func(t *testing.T, fx *consoleFixture) {
			if _, err := fx.rel.Put(context.Background(), broken, []byte(`{"v":1,"box":`), ""); err != nil {
				t.Fatal(err)
			}
		}},
		{"a host entry that does not decode", func(t *testing.T, fx *consoleFixture) {
			// Valid JSON and a versioned file, so the snapshot is complete;
			// the edge's typed decoder refuses the whole file for the
			// string stamp, and so does the door's election.
			raw := []byte(`{"v":1,"box":"box-b","eip":"192.0.2.2","region":"ie","hosts":{"other.example.com":{"role":"home","stamp":"bad"}}}`)
			if _, err := fx.rel.Put(context.Background(), broken, raw, ""); err != nil {
				t.Fatal(err)
			}
		}},
		{"a listing that fails", func(t *testing.T, fx *consoleFixture) {
			fx.srv.cfg.Releases = assetEdgesFailStore{Store: fx.rel}
		}},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx, token := assetsFixture(t, fmt.Sprintf("code-assets-status-unknown-%d", i))
			putAssetRecord(t, fx, "shop.example.com", "0123456789abcdef")
			putAssetRecord(t, fx, "shop-2.example.com", "fedcba9876543210")
			putStatusEdges(t, fx, "box-a", map[string]any{
				"shop.example.com":   map[string]any{"role": "home", "assets": statusBlock([]string{"/assets/"}, "0123456789abcdef", at)},
				"shop-2.example.com": map[string]any{"role": "home"},
			})
			byHost := func(reply assetStatusReply) map[string]int {
				m := map[string]int{}
				for i, in := range reply.Instances {
					m[in.Host] = i
				}
				return m
			}

			control := getAssetStatus(t, fx, token)
			idx := byHost(control)
			one, two := control.Instances[idx["shop.example.com"]], control.Instances[idx["shop-2.example.com"]]
			if len(control.Instances) != 2 || one.PublishedUnknown || one.PublishedGen != "0123456789abcdef" ||
				!samePathList(one.Paths, []string{"/assets/"}) {
				t.Fatalf("control: shop.example.com = %+v, want its published block", one)
			}
			if two.PublishedUnknown || two.PublishedGen != "" || two.PublishedAt != "" || len(two.Paths) != 0 {
				t.Fatalf("control: shop-2.example.com = %+v, want known and publishing nothing", two)
			}

			c.inject(t, fx)
			reply := getAssetStatus(t, fx, token)
			if len(reply.Instances) != 2 {
				t.Fatalf("status = %+v, want both instances listed", reply)
			}
			for _, in := range reply.Instances {
				if !in.PublishedUnknown || in.PublishedGen != "" || in.PublishedAt != "" || len(in.Paths) != 0 {
					t.Errorf("%s = %+v, want unknown published columns and nothing reported as published", in.Host, in)
				}
			}
			idx = byHost(reply)
			if g := reply.Instances[idx["shop.example.com"]].Gen; g != "0123456789abcdef" {
				t.Errorf("shop.example.com record gen = %q, want the record's", g)
			}
			if g := reply.Instances[idx["shop-2.example.com"]].Gen; g != "fedcba9876543210" {
				t.Errorf("shop-2.example.com record gen = %q, want the record's", g)
			}
		})
	}
}

// assetGetFailStore fails every Get of one key: a record the listing names
// but the store will not return.
type assetGetFailStore struct {
	release.Store
	key string
}

func (f assetGetFailStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == f.key {
		return nil, "", errors.New("assetGetFailStore: bucket unavailable")
	}
	return f.Store.Get(ctx, key)
}

// TestAssetsStatusIsIncompleteWhenARecordIsSkipped: a record the status door
// could not read, because its GET failed or its body does not decode, is an
// instance whose generation nobody checked, so the answer says it is not the
// whole app (truncated, which the CLI answers with EAC-25 rather than the
// purge-completion sentence). Each failure separately.
func TestAssetsStatusIsIncompleteWhenARecordIsSkipped(t *testing.T) {
	bad := provision.RecordKey(shipAssetsAccount, assetsApp, "shop-2.example.com")
	cases := []struct {
		name   string
		inject func(t *testing.T, fx *consoleFixture)
	}{
		{"a failed GET", func(t *testing.T, fx *consoleFixture) {
			putAssetRecord(t, fx, "shop-2.example.com", "fedcba9876543210")
			fx.srv.cfg.Releases = assetGetFailStore{Store: fx.rel, key: bad}
		}},
		{"a malformed record", func(t *testing.T, fx *consoleFixture) {
			if _, err := fx.rel.Put(context.Background(), bad, []byte(`{"schema":1,"host":`), ""); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx, token := assetsFixture(t, fmt.Sprintf("code-assets-status-skipped-%d", i))
			putAssetRecord(t, fx, "shop.example.com", "0123456789abcdef")
			if reply := getAssetStatus(t, fx, token); reply.Truncated {
				t.Fatalf("control: a whole listing reported truncated: %+v", reply)
			}
			c.inject(t, fx)
			reply := getAssetStatus(t, fx, token)
			if !reply.Truncated {
				t.Fatalf("status = %+v: a skipped record was reported as the whole app", reply)
			}
			if len(reply.Instances) != 1 || reply.Instances[0].Host != "shop.example.com" {
				t.Fatalf("status = %+v, want the readable instance listed", reply)
			}
		})
	}
}

// ---- the change message -----------------------------------------------------

// assetEvents is the app's audit rows for one action, newest first.
func assetEvents(t *testing.T, fx *consoleFixture, action string) []Event {
	t.Helper()
	events, err := fx.st.Events(shipAssetsAccountID, assetsApp, 50)
	if err != nil {
		t.Fatal(err)
	}
	var out []Event
	for _, e := range events {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

// TestAPIInstanceUpdateRecordsTheMessage: the reason a person types with
// set-assets reaches the audit row, beside the same detail as before, and a
// message that is not one short line is refused before anything is written.
func TestAPIInstanceUpdateRecordsTheMessage(t *testing.T) {
	fx, token := assetsFixture(t, "code-assets-patch-message")
	const host = "shop.example.com"
	putAssetRecord(t, fx, host, "0123456789abcdef")
	pu := fx.ts.URL + "/api/cli/apps/" + shipAssetsAccount + "/" + assetsApp + "/instances/" + host
	key := provision.RecordKey(shipAssetsAccount, assetsApp, host)

	status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"assets":"off","message":"  debugging a stale logo  "}`)
	if status != http.StatusOK {
		t.Fatalf("patch = %d %s", status, out)
	}
	rows := assetEvents(t, fx, "instance-update")
	if len(rows) != 1 {
		t.Fatalf("instance-update rows = %+v, want one", rows)
	}
	if rows[0].Message != "debugging a stale logo" || rows[0].Target != host || rows[0].TargetType != "instance" ||
		rows[0].Detail != "updated instance shop.example.com (assets) (cli)" {
		t.Fatalf("audit row = %+v, want the trimmed message, the instance target and the usual detail", rows[0])
	}

	// A bad message: refused with the activity sentence, record, serial and
	// audit untouched.
	raw, _, err := fx.rel.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	before := serial(t, fx)
	for _, bad := range []string{"two\\nlines", strings.Repeat("x", activityMessageMaxRunes+1)} {
		status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"assets":"on","message":"`+bad+`"}`)
		var body map[string]string
		_ = json.Unmarshal([]byte(out), &body)
		if status != http.StatusBadRequest || body["error"] != activityText.InvalidMessage {
			t.Fatalf("patch with message %.20q = %d %s, want 400 %q", bad, status, out, activityText.InvalidMessage)
		}
	}
	after, _, err := fx.rel.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(raw) || serial(t, fx) != before || len(assetEvents(t, fx, "instance-update")) != 1 {
		t.Fatal("a refused message changed the record, the serial or the audit")
	}

	// No message: still a row, with none.
	if status, _, out := rawReq(t, http.MethodPatch, pu, token, `{"assets":"on"}`); status != http.StatusOK {
		t.Fatalf("patch = %d %s", status, out)
	}
	if rows := assetEvents(t, fx, "instance-update"); len(rows) != 2 || rows[0].Message != "" {
		t.Fatalf("rows = %+v, want a second row with no message", rows)
	}
}

// TestPurgeRecordsTheMessage: the purge door reads its body, records the
// message on the one audit row (partial or complete), refuses a bad message
// before any record is written, and still takes no body at all.
func TestPurgeRecordsTheMessage(t *testing.T) {
	fx, token := assetsFixture(t, "code-assets-purge-message")
	for i, host := range purgeHosts {
		putAssetRecord(t, fx, host, strings.Repeat(string(rune('a'+i)), 16))
	}
	purge := func(body string) (int, string) {
		status, _, out := rawReq(t, http.MethodPost, assetsURL(fx)+"/purge", token, body)
		return status, out
	}

	// Refused first: nothing drawn, nothing audited.
	before := serial(t, fx)
	status, out := purge(`{"message":"two\nlines"}`)
	var body map[string]string
	_ = json.Unmarshal([]byte(out), &body)
	if status != http.StatusBadRequest || body["error"] != activityText.InvalidMessage {
		t.Fatalf("purge with a bad message = %d %s", status, out)
	}
	for i, host := range purgeHosts {
		if got := assetRecord(t, fx, host).AssetGen; got != strings.Repeat(string(rune('a'+i)), 16) {
			t.Fatalf("a refused purge changed %s to %q", host, got)
		}
	}
	if serial(t, fx) != before || len(assetEvents(t, fx, "assets-purge")) != 0 {
		t.Fatal("a refused purge bumped the serial or audited")
	}

	// A partial purge records the message too.
	fs := failRecords(fx)
	fs.fail(provision.RecordKey(shipAssetsAccount, assetsApp, purgeHosts[1]))
	if status, out := purge(`{"message":"after the logo change"}`); status != http.StatusOK {
		t.Fatalf("purge = %d %s", status, out)
	}
	rows := assetEvents(t, fx, "assets-purge")
	if len(rows) != 1 || rows[0].Message != "after the logo change" || rows[0].TargetType != "app" || rows[0].Target != assetsApp ||
		!strings.Contains(rows[0].Detail, "not changed: "+purgeHosts[1]) {
		t.Fatalf("audit rows = %+v, want one with the message and the unchanged host", rows)
	}

	// No body at all, as before: a purge with no message.
	fs.fail("")
	if status, out := purge(``); status != http.StatusOK {
		t.Fatalf("bodyless purge = %d %s", status, out)
	}
	if rows := assetEvents(t, fx, "assets-purge"); len(rows) != 2 || rows[0].Message != "" {
		t.Fatalf("rows = %+v, want a second row with no message", rows)
	}
}
