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
	"github.com/carlosframework/platform/internal/seeds"
)

// RHA-P1a-C1 and C2 as approved, for host region name "ie" / "the home region".
const (
	haMoveC1   = "ie has high availability turned on. offline moves into or out of it are not available yet"
	haImportC2 = "ie has high availability turned on. imports into it are not available yet"
)

// markHA writes the record's HA flag as a fixture, the way a born-HA create
// leaves it.
func markHA(t *testing.T, rel release.Store, acct, app, host string) {
	t.Helper()
	key := provision.RecordKey(acct, app, host)
	raw, etag, err := rel.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	var rec provision.Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	rec.HA = true
	raw, err = json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rel.Put(context.Background(), key, raw, etag); err != nil {
		t.Fatal(err)
	}
}

func TestCreateStampsBornHA(t *testing.T) {
	fx, token := instanceFixture(t, "code-born-ha")
	m := offlineManifest()
	m.Regions, m.Pool = nil, ""
	enableInstances(t, fx, "shop", m)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.HARegions = []string{"ie"}
	u := instancesURL(fx, "bab", "shop")
	create := func(host, region string) *provision.Record {
		t.Helper()
		if c, _, out := rawReq(t, http.MethodPost, u, token, `{"host":"`+host+`","region":"`+region+`"}`); c != http.StatusCreated {
			t.Fatalf("create %s = %d %s", host, c, out)
		}
		rec, err := provision.GetRecord(context.Background(), fx.rel, "bab", "shop", host)
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	if c, _, out := rawReq(t, http.MethodPost, u, token, `{"host":"remote.shop.example.com","region":"ie"}`); c != http.StatusConflict || errorText(out) != "high availability data creation is not available yet in ie. use the console's home region without a pool." {
		t.Fatalf("remote HA create = %d %s", c, out)
	}
	haEmptyHomeData(t, fx.srv)
	if rec := create("ha.shop.example.com", "ie"); !rec.HA || rec.Region != "" {
		t.Fatal("a host created in an HA region is not stamped")
	}
	// A create outside the console's region needs an active hostname
	// history (H3-M6, createleftovers.go): the mark is its only proof.
	forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"region:uk"}})
	if rec := create("legacy.shop.example.com", "uk"); rec.HA {
		t.Fatal("stamped outside an HA region")
	}
	forceHostsState(t, fx.srv, provision.HostsState{Mode: provision.HostsModeIncomplete})
	// The home region's records keep region "", and match by the home code.
	fx.srv.cfg.HomeRegion = "ie"
	if rec := create("home.shop.example.com", ""); rec.Region != "" || !rec.HA {
		t.Fatalf("home record = region %q, HA %v; want the home code to match", rec.Region, rec.HA)
	}
	fx.srv.cfg.HARegions = nil
	if rec := create("off.shop.example.com", "ie"); rec.HA {
		t.Fatal("stamped with CONSOLE_HA_REGIONS unset")
	}
}

// Seed copies retain P1a behavior; B6 stamps only new native sidecars.
func TestSeedsRemainLegacyAndSidecarsBornHA(t *testing.T) {
	f := newFromFixture(t, 1)
	f.fx.srv.cfg.HomeRegion = "ie"
	f.fx.srv.cfg.HARegions = []string{"ie"}
	createCapacityEvidence(t, f.fx.srv, "allow", nil)
	rec := f.copy(t, fromBody)
	if rec.HA {
		t.Fatal("a --from copy was stamped HA")
	}
	// The same console stamps a plain create, so the copy's flag is the door's.
	if c, _, out := rawReq(t, http.MethodPost, f.url, f.token, `{"host":"plain.shop.example.com"}`); c != http.StatusCreated {
		t.Fatalf("plain create = %d %s", c, out)
	}
	if plain, err := f.record(t, "plain.shop.example.com"); err != nil || !plain.HA {
		t.Fatalf("plain create in the HA home = %+v, %v", plain, err)
	}

	fx, token := instanceFixture(t, "code-ha-sidecar")
	fx.srv.cfg.HARegions = []string{"ie"}
	haEmptyHomeData(t, fx.srv)
	createCapacityEvidence(t, fx.srv, "allow", nil)
	m := titoSidecarManifest()
	m.Regions, m.Pool = nil, ""
	enableSidecars(t, fx, "titogo", m)
	if c, _, out := rawReq(t, http.MethodPost, sidecarsURL(fx, "bab", "titogo"), token, `{"name":"bot"}`); c != http.StatusCreated {
		t.Fatalf("sidecar create = %d %s", c, out)
	}
	sidecar, err := provision.GetSidecarRecord(context.Background(), fx.rel, "bab", "titogo", "bot")
	if err != nil || !sidecar.HA || sidecar.Region != "" {
		t.Fatalf("sidecar birth = %+v, %v", sidecar, err)
	}

}

func TestMoveDoorsRefuseHAHostBeforeAnyWrite(t *testing.T) {
	for _, door := range []string{"offline start", "offline stage", "legacy move", "phase 1 move"} {
		t.Run(door, func(t *testing.T) {
			w := newOfflineWorld(t, oneEach...)
			if door == "phase 1 move" {
				enableMovesPhase1(w.fx)
			}
			markHA(t, w.fx.rel, "bab", "shop", offlineHost)
			path, body := "", `{"region":"uk"}`
			switch door {
			case "offline stage":
				path = "/stage"
			case "legacy move", "phase 1 move":
				w.base = strings.TrimSuffix(w.base, "/offline")
			}
			w.refused(http.MethodPost, path, body, http.StatusConflict, haMoveC1)
		})
	}
}

// A home-region record (region "") names the console's home by its code.
func TestMoveRefusalNamesTheHomeRegion(t *testing.T) {
	w := newOfflineWorldIn(t, "ie", "", oneEach...)
	markHA(t, w.fx.rel, "bab", "shop", offlineHost)
	w.refused(http.MethodPost, "", `{"region":"uk"}`, http.StatusConflict, haMoveC1)
}

func TestPlaceRefusedForAppWithHAHost(t *testing.T) {
	fx, token := placeSeedFixture(t, "code-place-ha")
	putSeededRecord(t, fx.rel, "plain.example.com", "ie", seeds.KindReplica, seeds.StatePlaced)
	putSeededRecord(t, fx.rel, seedMoveHost, "ie", seeds.KindReplica, seeds.StatePlaced)
	markHA(t, fx.rel, fx.sqid, "shop", seedMoveHost)
	before := bucketState(t, fx.rel)
	code, _, raw := rawReq(t, http.MethodPost, placeURL(fx, "shop"), token, `{"target":"fleet/pi"}`)
	if code != http.StatusConflict || errorText(raw) != haMoveC1 {
		t.Fatalf("place = %d %s", code, raw)
	}
	assertNotPlaced(t, fx, "plain.example.com", seedMoveHost)
	after := bucketState(t, fx.rel)
	if len(after) != len(before) {
		t.Fatalf("a refused place wrote: %d objects before, %d after", len(before), len(after))
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("a refused place changed %s", k)
		}
	}
}

func TestImportRefusedIntoHARegionInOneBoxRegion(t *testing.T) {
	f := newImportFixture(t)
	f.fx.srv.cfg.HomeRegion = "ie"
	f.fx.srv.cfg.HARegions = []string{"ie"}
	code, out := beginImport(t, f, importHost, importSHA, 10)
	if code != http.StatusConflict || str(t, out, "error") != haImportC2 {
		t.Fatalf("begin = %d %v", code, out)
	}
	f.requireNoRecord(t, importHost)
	f.requireNothingUploaded(t)
}

// An import already begun (before the region turned HA) is refused at its
// upload and stopped doors too, writing nothing.
func TestImportUploadAndStoppedRefusedInHARegion(t *testing.T) {
	f := newImportFixture(t)
	code, out := beginImport(t, f, importHost, importSHA, 10)
	f.requireBegun(t, code, out, importHost)
	f.fx.srv.cfg.HomeRegion = "ie"
	f.fx.srv.cfg.HARegions = []string{"ie"}
	before := bucketState(t, f.fx.rel)
	if code, out, err := putImport(f, importHost, []byte("x")); err != nil || code != http.StatusConflict || str(t, out, "error") != haImportC2 {
		t.Fatalf("upload = %d %v, %v", code, out, err)
	}
	if c, out := postImport(t, f, importHost, "stopped"); c != http.StatusConflict || str(t, out, "error") != haImportC2 {
		t.Fatalf("stopped = %d %v", c, out)
	}
	after := bucketState(t, f.fx.rel)
	if len(after) != len(before) {
		t.Fatalf("a refusal wrote: %d objects before, %d after", len(before), len(after))
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("a refusal changed %s", k)
		}
	}
}

// Only instance-kind records are born HA: a static record in an HA region
// is not stamped, so its own move is not refused with C1.
func TestStaticRecordIsNotStampedAndDoesNotBlockAMove(t *testing.T) {
	w := newOfflineWorld(t, oneEach...)
	w.fx.srv.cfg.HARegions = []string{"ie"}
	createCapacityEvidence(t, w.fx.srv, "allow", nil)
	const staticHost = "site.shop.example.com"
	u := instancesURL(w.fx, "bab", "shop")
	if c, _, out := rawReq(t, http.MethodPost, u, w.token, `{"host":"`+staticHost+`","kind":"static","region":"ie"}`); c != http.StatusCreated {
		t.Fatalf("static create = %d %s", c, out)
	}
	rec, err := provision.GetRecord(context.Background(), w.fx.rel, "bab", "shop", staticHost)
	if err != nil || rec.HA || rec.KindOrDefault() != "static" {
		t.Fatalf("static record = %+v, %v; want unstamped", rec, err)
	}
	for _, p := range []string{"/move/offline", "/move"} {
		for _, dest := range []string{"uk", "ie"} {
			c, _, out := rawReq(t, http.MethodPost, u+"/"+staticHost+p, w.token, `{"region":"`+dest+`"}`)
			if strings.Contains(out, "high availability") {
				t.Fatalf("%s refused a static record as HA: %d %s", p, c, out)
			}
		}
	}
	// And an instance record made in the same console is stamped, so the
	// check above is the kind's doing.
	haEmptyHomeData(t, w.fx.srv)
	if c, _, out := rawReq(t, http.MethodPost, u, w.token, `{"host":"inst.shop.example.com","region":"ie"}`); c != http.StatusCreated {
		t.Fatalf("instance create = %d %s", c, out)
	}
	if inst, err := provision.GetRecord(context.Background(), w.fx.rel, "bab", "shop", "inst.shop.example.com"); err != nil || !inst.HA {
		t.Fatalf("instance record = %+v, %v; want stamped", inst, err)
	}
}

// putHARecord creates a born-HA record of shop in region, as the create
// door leaves one.
func putHARecord(t *testing.T, st release.Store, sqid, host, region string) {
	t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.SplitN(host, ".", 2)[0], App: "shop", Account: sqid,
		Region: region, Channel: "stable", CreatedAt: time.Now().UTC(), HA: true}
	if err := provision.CreateRecord(context.Background(), st, rec); err != nil {
		t.Fatal(err)
	}
}

// Final review F3: an HA record created after the place's preflight read
// and before its walk is refused under SetRecordRegion's CAS. The place
// answers RHA-P1a-C1, as its preflight does, and the record is not moved.
func TestPlaceRefusesAnHARecordCreatedBetweenItsScans(t *testing.T) {
	fx, token := placeSeedFixture(t, "code-place-ha-race")
	putSeededRecord(t, fx.rel, "plain.example.com", "ie", seeds.KindReplica, seeds.StatePlaced)
	fx.srv.cfg.Releases = &createOnSecondListStore{Store: fx.rel, prefix: provision.RecordsPrefix(fx.sqid, "shop"), create: func(st release.Store) {
		putHARecord(t, st, fx.sqid, seedMoveHost, "ie")
	}}
	code, _, raw := rawReq(t, http.MethodPost, placeURL(fx, "shop"), token, `{"target":"fleet/pi"}`)
	if code != http.StatusConflict || errorText(raw) != haMoveC1 {
		t.Fatalf("place = %d %s", code, raw)
	}
	got, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "shop", seedMoveHost)
	if err != nil || got.Region != "ie" || !got.HA {
		t.Fatalf("the late HA record was moved: %+v, %v", got, err)
	}
}
