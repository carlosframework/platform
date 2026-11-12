package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/geo"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The three questions every rootfs door asks (rootfs apps Plan 4 Task 2):
// what the creating release says, whether a placement is the account's own
// boxes, and whether a box there has passed its rootfs check. App shop in
// account bab, fleets home and away, hosts under example.com.

// shipRootfsRelease ships a rootfs release of app (Plan 1's shape).
func shipRootfsRelease(t *testing.T, fx *consoleFixture, app, version string, hibernate bool) {
	t.Helper()
	m := release.Manifest{
		Schema: 1, App: app, Version: version, Kind: release.KindRootfs, BuiltAt: "2026-10-24T10:00:00Z",
		Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile}},
		Processes: map[string]release.Process{release.ProcessWeb: {Command: []string{"/rails/bin/web"}}},
		Hibernate: hibernate,
	}
	if err := release.Ship(context.Background(), fx.rel, fx.sqid, m,
		map[string][]byte{release.RootfsArtifactKey: []byte("hsqs" + version)}); err != nil {
		t.Fatal(err)
	}
	fx.forgetFrame(app)
}

// writeFleetBox writes one heartbeat for a box of fleet (fleet == "" is a
// platform box in region).
func writeFleetBox(t *testing.T, fx *consoleFixture, fleet, label, region string, ready bool, at time.Time) {
	t.Helper()
	writeFleetBoxOn(t, fx, fleet, label, region, ready, at, "v"+release.RootfsLifecycleFloor.String())
}

// writeFleetBoxOn is writeFleetBox with the box's platform release named
// (BoxMetrics.Release; "" for a heartbeat that names none).
func writeFleetBoxOn(t *testing.T, fx *consoleFixture, fleet, label, region string, ready bool, at time.Time, rel string) {
	t.Helper()
	var s release.Store = fx.rel
	if fleet != "" {
		s = release.NewPrefixStore(fx.rel, "fleets/"+fleet+"/")
	}
	b := status.Box{GeneratedAt: at, Label: label, Region: region,
		Metrics: &status.BoxMetrics{Layout: &status.LayoutReport{Mode: "nested"}, RootfsReady: ready, Release: rel, PrevRelease: "none"}}
	if err := status.WriteBox(context.Background(), s, b); err != nil {
		t.Fatal(err)
	}
}

// registerFleetBox adds label to fleet's box list in the registry, active.
func registerFleetBox(t *testing.T, reg *registry.Registry, fleet, label string) {
	t.Helper()
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: fleet, Label: label,
		TokenHash: strings.Repeat("a", 64), Status: "active", AddedAt: time.Now().Unix()}); err != nil {
		t.Fatal(err)
	}
}

func refStatus(ref *doorRefusal) int {
	if ref == nil {
		return 0
	}
	return ref.Status
}

// rootfsDoorWorld is a console with the app shop in bab, a token, the
// registry, the owned fleets home and away (through the real door), and a
// fleet theirs that belongs to another account.
func rootfsDoorWorld(t *testing.T, code string) (*consoleFixture, *registry.Registry) {
	t.Helper()
	fx, _, reg := rootfsDoorWorldToken(t, code)
	return fx, reg
}

// rootfsDoorWorldToken is rootfsDoorWorld with the owner's CLI token.
func rootfsDoorWorldToken(t *testing.T, code string) (*consoleFixture, string, *registry.Registry) {
	t.Helper()
	fx, token := fleetFixture(t, code)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	reg := openTestReg(t, fx)
	t.Cleanup(func() { reg.Close() })
	for _, f := range []string{"home", "away"} {
		if st, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new",
			map[string]string{"name": f, "bucket": f + "-fleet-data"}, token); st != http.StatusOK {
			t.Fatalf("create fleet %s = %d %v", f, st, body)
		}
	}
	if _, err := reg.CreateFleet(registry.Fleet{Name: "theirs", Account: "zzz", Bucket: "theirs-data"}); err != nil {
		t.Fatal(err)
	}
	return fx, token, reg
}

// fleetFailReg is the registry with GetFleet and ListFleetBoxes failing.
type fleetFailReg struct{ consoleRegistry }

func (fleetFailReg) GetFleet(string) (*registry.Fleet, error) {
	return nil, errors.New("injected fleet read failure")
}

func (fleetFailReg) ListFleetBoxes(string) ([]registry.FleetBox, error) {
	return nil, errors.New("injected fleet box list failure")
}

func TestRootfsHeadReadsTheChannelHead(t *testing.T) {
	fx, _ := rootfsDoorWorld(t, "code-rfs-head")
	shipRootfsRelease(t, fx, "shop", "r1", true)
	seedChannel(t, fx, "shop", "edge", "r1")
	head, ref := fx.srv.rootfsHeadFor(context.Background(), fx.sqid, "shop", "edge")
	if ref != nil || head != (rootfsHead{Rootfs: true, Hibernate: true, Version: "r1"}) {
		t.Fatalf("head %+v, %v", head, ref)
	}
}

// Review Focus 1: a channel pointer the console cannot read or verify never
// decides binary for an app whose history holds rootfs releases.
func TestRootfsHeadFallsBackToHistory(t *testing.T) {
	fx, _ := rootfsDoorWorld(t, "code-rfs-history")
	shipRootfsRelease(t, fx, "shop", "r1", false)
	// No pointer at all, then a pointer the console cannot verify.
	for _, ch := range []string{"edge", "broken"} {
		if ch == "broken" {
			if _, err := fx.rel.Put(context.Background(), release.ChannelKey(fx.sqid, "shop", "broken"), []byte(`{"payload":"x","sig":"y"}`), ""); err != nil {
				t.Fatal(err)
			}
		}
		head, ref := fx.srv.rootfsHeadFor(context.Background(), fx.sqid, "shop", ch)
		if ref != nil || head != (rootfsHead{Rootfs: true, Version: "r1"}) {
			t.Fatalf("%s: head %+v, %v; want rootfs from history", ch, head, ref)
		}
	}
	// A pointer whose manifest cannot be read falls back too, and the
	// history read then fails closed: never binary.
	seedChannel(t, fx, "shop", "edge", "r1")
	fx.srv.cfg.Releases = &failGetStore{Store: fx.rel, key: release.ManifestKey(fx.sqid, "shop", "r1")}
	if head, ref := fx.srv.rootfsHeadFor(context.Background(), fx.sqid, "shop", "edge"); refStatus(ref) != http.StatusBadGateway || head != (rootfsHead{}) {
		t.Fatalf("unreadable head manifest: head %+v, %v; want 502", head, ref)
	}
}

func TestRootfsHeadIsBinaryForBinaryAndNewApps(t *testing.T) {
	fx, _ := rootfsDoorWorld(t, "code-rfs-binary")
	// kass is binary: its readable head, and its history with no pointer.
	for _, ch := range []string{"stable", "nosuch"} {
		if head, ref := fx.srv.rootfsHeadFor(context.Background(), fx.sqid, "kass", ch); ref != nil || head != (rootfsHead{}) {
			t.Errorf("kass %s: head %+v, %v; want binary", ch, head, ref)
		}
	}
	// shop has no release and no marker: no first ship has fixed its kind.
	if head, ref := fx.srv.rootfsHeadFor(context.Background(), fx.sqid, "shop", "edge"); ref != nil || head != (rootfsHead{Unfixed: true}) {
		t.Errorf("shop: head %+v, %v; want unfixed", head, ref)
	}
}

// Astra R2 finding 2: a first ship that has written its kind marker but not
// its manifest already decides.
func TestRootfsHeadReadsAnUnpublishedFirstShip(t *testing.T) {
	fx, _ := rootfsDoorWorld(t, "code-rfs-marker")
	m := release.Manifest{Schema: 1, App: "shop", Version: "r1", Kind: release.KindRootfs, Hibernate: true,
		Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile, SHA256: strings.Repeat("a", 64), Size: 1}},
		Processes: map[string]release.Process{release.ProcessWeb: {Command: []string{"/rails/bin/web"}}}}
	if err := release.EstablishFirstKind(context.Background(), fx.rel, fx.sqid, &m); err != nil {
		t.Fatal(err)
	}
	head, ref := fx.srv.rootfsHeadFor(context.Background(), fx.sqid, "shop", "edge")
	if ref != nil || head != (rootfsHead{Rootfs: true, Hibernate: true, Version: "r1"}) {
		t.Fatalf("head %+v, %v", head, ref)
	}
}

func TestRootfsHeadRefusesWhenHistoryIsUnreadable(t *testing.T) {
	fx, _ := rootfsDoorWorld(t, "code-rfs-unreadable")
	fx.srv.cfg.Releases = listFailStore{fx.rel}
	head, ref := fx.srv.rootfsHeadFor(context.Background(), fx.sqid, "shop", "edge")
	if refStatus(ref) != http.StatusBadGateway || ref.Msg != rootfsReleasesUnreadableMsg || head != (rootfsHead{}) {
		t.Fatalf("head %+v, %v; want 502 C08", head, ref)
	}
}

func TestRootfsPlacementRefusal(t *testing.T) {
	fx, reg := rootfsDoorWorld(t, "code-rfs-place")
	acct := fixtureAccount(fx)
	notOwn := fmt.Sprintf(rootfsNotOwnBoxesMsg, "shop")
	pooled := fmt.Sprintf(rootfsPoolMsg, "shop")
	for _, tc := range []struct {
		single       bool
		placed, pool string
		status       int
		msg          string
	}{
		{false, "fleet/home", "", 0, ""},
		{false, "fleet/away", "", 0, ""},
		{false, "", "", http.StatusConflict, notOwn},
		{false, "fleet/theirs", "", http.StatusConflict, notOwn}, // another account's fleet
		{false, "fleet/nosuch", "", http.StatusConflict, notOwn},
		{false, "uk", "", http.StatusConflict, notOwn},
		{false, "fleet/home", "gold", http.StatusConflict, pooled}, // pools never in v1
		{true, "", "", 0, ""},
		{true, "fleet/theirs", "", 0, ""},
		{true, "", "gold", http.StatusConflict, pooled}, // Plan 3 D6 refuses a pooled rootfs record on every deployment (D9)
	} {
		fx.srv.cfg.DeploymentSingleTenant = tc.single
		ref := fx.srv.rootfsPlacementRefusal(reg, acct, "shop", tc.placed, tc.pool)
		if got := refStatus(ref); got != tc.status || (ref != nil && ref.Msg != tc.msg) {
			t.Errorf("%+v: got %v", tc, ref)
		}
	}
	// A fleet row that cannot be read answers as the place door does.
	fx.srv.cfg.DeploymentSingleTenant = false
	ref := fx.srv.rootfsPlacementRefusal(fleetFailReg{reg}, acct, "shop", "fleet/home", "")
	if refStatus(ref) != http.StatusInternalServerError || ref.Msg != "could not check the fleet" {
		t.Errorf("GetFleet error: %v", ref)
	}
}

// Review Focus 3: a ready box that is stale, detached, on another fleet of
// the same account, or never registered to the fleet does not count.
func TestRootfsReadyCountsOnlyFreshBoxesOfThePlacement(t *testing.T) {
	fx, reg := rootfsDoorWorld(t, "code-rfs-ready")
	for _, l := range []string{"pi-1", "pi-2", "pi-4"} {
		registerFleetBox(t, reg, "home", l)
	}
	registerFleetBox(t, reg, "away", "pi-3")
	if err := reg.SetFleetBoxStatus("home", "pi-4", "detached"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	writeFleetBox(t, fx, "home", "pi-1", "", false, now)                  // fresh, not ready
	writeFleetBox(t, fx, "home", "pi-2", "", true, now.Add(-2*time.Hour)) // ready, stale
	writeFleetBox(t, fx, "away", "pi-3", "", true, now)                   // ready, another fleet
	writeFleetBox(t, fx, "home", "pi-4", "", true, now)                   // ready, detached
	writeFleetBox(t, fx, "home", "pi-5", "", true, now)                   // ready, never registered
	writeFleetBox(t, fx, "", "pi-6", "", true, now)                       // ready, a platform box
	want := fmt.Sprintf(rootfsFleetNotReadyMsg, "home")
	if ref := fx.srv.rootfsReadyRefusal(context.Background(), reg, "fleet/home", ""); refStatus(ref) != http.StatusConflict || ref.Msg != want {
		t.Fatalf("not ready: %v", ref)
	}
	writeFleetBox(t, fx, "home", "pi-1", "", true, now)
	if ref := fx.srv.rootfsReadyRefusal(context.Background(), reg, "fleet/home", ""); ref != nil {
		t.Fatalf("ready: %v", ref)
	}
	// A heartbeat with no metrics is not ready.
	if boxRootfsReady(status.Box{Label: "pi-1"}) {
		t.Error("a box with no metrics read as ready")
	}
}

func TestRootfsReadyOnASingleTenantRegion(t *testing.T) {
	fx, reg := rootfsDoorWorld(t, "code-rfs-region")
	fx.srv.cfg.DeploymentSingleTenant = true
	fx.srv.cfg.HomeRegion = "ie"
	now := time.Now()
	writeFleetBox(t, fx, "", "box-1", "ie", false, now)                // home, fresh, not ready
	writeFleetBox(t, fx, "", "box-2", "", true, now.Add(-2*time.Hour)) // home, ready, stale
	writeFleetBox(t, fx, "", "box-3", "uk", true, now)                 // uk, ready
	writeFleetBox(t, fx, "", "box-4", "us", false, now)                // us, not ready
	writeFleetBox(t, fx, "home", "pi-1", "", true, now)                // a fleet box: not the platform's
	registerFleetBox(t, reg, "home", "pi-1")
	// Row 2.8: C06 names the region by its place, as the create door's
	// other region refusals do, never by its code.
	ref := fx.srv.rootfsReadyRefusal(context.Background(), reg, "", "")
	if refStatus(ref) != http.StatusConflict || ref.Msg != fmt.Sprintf(rootfsRegionNotReadyMsg, "ie") {
		t.Fatalf("home with no edges: %v", ref)
	}
	// With no home name and no edges the sentence still names a place.
	fx.srv.cfg.HomeRegion = ""
	if ref := fx.srv.rootfsReadyRefusal(context.Background(), reg, "", ""); refStatus(ref) != http.StatusConflict ||
		ref.Msg != fmt.Sprintf(rootfsRegionNotReadyMsg, "home") {
		t.Fatalf("unnamed home: %v", ref)
	}
	fx.srv.cfg.HomeRegion = "ie"
	setEdges(t, fx, map[string]string{"edge-ie": edgeJSON("edge-ie", "5.6.7.8", "eu-west-1", "", eligibleBox)})
	place := geo.PlaceName("eu-west-1", "")
	if place == "" || place == "ie" {
		t.Fatalf("no place for eu-west-1: %q", place)
	}
	ref = fx.srv.rootfsReadyRefusal(context.Background(), reg, "", "")
	if want := fmt.Sprintf(rootfsRegionNotReadyMsg, place); refStatus(ref) != http.StatusConflict || ref.Msg != want {
		t.Fatalf("home: %v, want %q", ref, want)
	}
	if ref := fx.srv.rootfsReadyRefusal(context.Background(), reg, "", "uk"); ref != nil {
		t.Fatalf("uk: %v", ref)
	}
	if ref := fx.srv.rootfsReadyRefusal(context.Background(), reg, "", "us"); refStatus(ref) != http.StatusConflict {
		t.Fatalf("us: %v", ref)
	}
}

// [Whole-branch review P1-2] The mixed-version barrier: every fresh box
// of the placement must run a platform release at or above the rootfs
// floor, since a box from before it (one that already publishes
// rootfs_ready) mints a binary row for a rootfs record. An old box among
// new ones refuses, so does a heartbeat naming no release or one that does
// not parse; all new passes; a stale old box, like a stale ready one, is
// not a candidate. On a fleet (C05) and a single-tenant region (C06).
func TestRootfsReadyRefusesAPlacementWithABoxBelowTheFloor(t *testing.T) {
	fx, reg := rootfsDoorWorld(t, "code-rfs-ready-floor")
	fx.srv.cfg.DeploymentSingleTenant = true
	now := time.Now()
	for _, l := range []string{"pi-1", "pi-2", "pi-3"} {
		registerFleetBox(t, reg, "home", l)
	}
	fleetWant := fmt.Sprintf(rootfsFleetNotReadyMsg, "home")
	regionWant := fmt.Sprintf(rootfsRegionNotReadyMsg, "home")
	write := func(label, rel string, ready bool, at time.Time) {
		t.Helper()
		writeFleetBoxOn(t, fx, "home", label, "", ready, at, rel)
		writeFleetBoxOn(t, fx, "", label, "", ready, at, rel)
	}
	// below is the release the old box names: C139 and C140 name it and
	// the box; a box naming none gets C05 and C06 (round 2 P2).
	check := func(what string, refused bool, below string) {
		t.Helper()
		wants := map[string]string{"fleet/home": fleetWant, "": regionWant}
		if below != "" {
			wants = map[string]string{
				"fleet/home": fmt.Sprintf(rootfsFleetBelowFloorMsg, "home", "pi-3", below),
				"":           fmt.Sprintf(rootfsRegionBelowFloorMsg, "home", "pi-3", below, "home"),
			}
		}
		for placed, want := range wants {
			ref := fx.srv.rootfsReadyRefusal(context.Background(), reg, placed, "")
			if refused && (refStatus(ref) != http.StatusConflict || ref.Msg != want) {
				t.Errorf("%s, %q: %v; want 409 %q", what, placed, ref, want)
			}
			if !refused && ref != nil {
				t.Errorf("%s, %q: %v; want admitted", what, placed, ref)
			}
		}
	}
	write("pi-1", "v0.29.0", true, now)
	write("pi-2", "v0.30.1", false, now)
	check("all new", false, "")
	for _, rel := range []string{"v0.28.17", "v0.28.99", "", "4f3c2a1", "dev"} {
		write("pi-3", rel, rel == "v0.28.17", now)
		check("an old or unplaceable box ("+rel+") beside new ones", true, rel)
	}
	// Two old boxes: the first by label is named.
	write("pi-2", "v0.28.20", false, now)
	write("pi-3", "v0.28.17", true, now)
	if ref := fx.srv.rootfsReadyRefusal(context.Background(), reg, "fleet/home", ""); ref == nil ||
		ref.Msg != fmt.Sprintf(rootfsFleetBelowFloorMsg, "home", "pi-2", "v0.28.20") {
		t.Errorf("two old boxes: %v; want pi-2 named", ref)
	}
	write("pi-2", "v0.30.1", false, now)
	write("pi-3", "v0.28.17", true, now.Add(-2*time.Hour))
	check("a stale old box", false, "")
	// A fresh heartbeat with no metrics names no release.
	if boxAtRootfsFloor(status.Box{Label: "pi-1"}) {
		t.Error("a box with no metrics read as at the floor")
	}
}

func TestRootfsReadyRefusesWhenItCannotLook(t *testing.T) {
	fx, reg := rootfsDoorWorld(t, "code-rfs-ready-err")
	registerFleetBox(t, reg, "home", "pi-1")
	writeFleetBox(t, fx, "home", "pi-1", "", true, time.Now())
	if ref := fx.srv.rootfsReadyRefusal(context.Background(), fleetFailReg{reg}, "fleet/home", ""); refStatus(ref) != http.StatusServiceUnavailable || ref.Msg != rootfsReadyUnreadableMsg {
		t.Errorf("box list error: %v", ref)
	}
	fx.srv.cfg.Releases = listFailStore{fx.rel}
	for _, placed := range []string{"fleet/home", ""} {
		if ref := fx.srv.rootfsReadyRefusal(context.Background(), reg, placed, ""); refStatus(ref) != http.StatusServiceUnavailable || ref.Msg != rootfsReadyUnreadableMsg {
			t.Errorf("%q heartbeat error: %v", placed, ref)
		}
	}
}

// ---- Plan 4 Task 3: instance create mints rootfs records ----

const rootfsShopHost = "shop.example.com"

// rootfsShopManifest is shop's instances manifest (row 2.9): no pool, no
// seed, hosts under example.com, following channel edge.
func rootfsShopManifest() provision.Manifest {
	return provision.Manifest{Schema: 1, App: "shop", Domain: "example.com", Channel: "edge"}
}

// rootfsCreateWorld is rootfsDoorWorld with shop's instances enabled from
// m, and the owner's token.
func rootfsCreateWorld(t *testing.T, code string, m provision.Manifest) (*consoleFixture, string, *registry.Registry) {
	t.Helper()
	fx, token, reg := rootfsDoorWorldToken(t, code)
	enableInstances(t, fx, "shop", m)
	return fx, token, reg
}

// placeShop places shop on fleet through the place door. A rootfs app is
// placed before its first ship: the door refuses a rootfs-kind app (C24).
func placeShop(t *testing.T, fx *consoleFixture, token, fleet string) {
	t.Helper()
	if code, _, raw := rawReq(t, http.MethodPost, placeURL(fx, "shop"), token, `{"target":"fleet/`+fleet+`"}`); code != http.StatusOK {
		t.Fatalf("place shop on %s = %d %s", fleet, code, raw)
	}
}

// fleetBoxNow registers label on fleet, active, with a fresh heartbeat.
func fleetBoxNow(t *testing.T, fx *consoleFixture, reg *registry.Registry, fleet, label string, ready bool) {
	t.Helper()
	registerFleetBox(t, reg, fleet, label)
	writeFleetBox(t, fx, fleet, label, "", ready, time.Now())
}

// shipShop ships rootfs release r1 of shop and points channel edge at it.
func shipShop(t *testing.T, fx *consoleFixture, hibernate bool) {
	t.Helper()
	shipRootfsRelease(t, fx, "shop", "r1", hibernate)
	seedChannel(t, fx, "shop", "edge", "r1")
}

// placedRootfsApp is shop placed on fleet home with one box (ready or not),
// manifest m, and rootfs r1 on edge.
func placedRootfsApp(t *testing.T, code string, m provision.Manifest, ready, hibernate bool) (*consoleFixture, string) {
	t.Helper()
	fx, token, reg := rootfsCreateWorld(t, code, m)
	placeShop(t, fx, token, "home")
	fleetBoxNow(t, fx, reg, "home", "pi-1", ready)
	shipShop(t, fx, hibernate)
	return fx, token
}

// rootfsReadyFleetApp is shop on fleet home with a ready box and rootfs r1
// on edge.
func rootfsReadyFleetApp(t *testing.T, code string, hibernate bool) (*consoleFixture, string) {
	t.Helper()
	return placedRootfsApp(t, code, rootfsShopManifest(), true, hibernate)
}

func readyApp(t *testing.T) (*consoleFixture, string) {
	return rootfsReadyFleetApp(t, "code-rfs-ready-app", false)
}

func notReadyFleetApp(t *testing.T) (*consoleFixture, string) {
	return placedRootfsApp(t, "code-rfs-not-ready", rootfsShopManifest(), false, false)
}

func pooledRootfsApp(t *testing.T) (*consoleFixture, string) {
	m := rootfsShopManifest()
	m.Pool = "gold"
	return placedRootfsApp(t, "code-rfs-pooled", m, true, false)
}

// unplacedRootfsApp is shop with no placement and rootfs r1 on edge.
func unplacedRootfsApp(t *testing.T) (*consoleFixture, string) {
	t.Helper()
	fx, token, _ := rootfsCreateWorld(t, "code-rfs-unplaced", rootfsShopManifest())
	shipShop(t, fx, false)
	return fx, token
}

func createShop(t *testing.T, fx *consoleFixture, token, body string) (int, string) {
	t.Helper()
	code, _, raw := rawReq(t, http.MethodPost, instancesURL(fx, fx.sqid, "shop"), token, body)
	return code, raw
}

// storedShop reads shop's record of host, and its stored JSON's keys.
func storedShop(t *testing.T, fx *consoleFixture, host string) (*provision.Record, map[string]json.RawMessage) {
	t.Helper()
	rec, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "shop", host)
	if err != nil {
		t.Fatalf("read %s: %v", host, err)
	}
	raw, _, err := fx.rel.Get(context.Background(), provision.RecordKey(fx.sqid, "shop", host))
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	return rec, keys
}

func noShopRecord(t *testing.T, fx *consoleFixture, host string) {
	t.Helper()
	if _, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "shop", host); err == nil {
		t.Fatalf("a refused create wrote %s", host)
	}
}

func TestRootfsCreateMintsRuntimeAndAlwaysOn(t *testing.T) {
	fx, token := rootfsReadyFleetApp(t, "code-rfs-create", false)
	if code, out := createShop(t, fx, token, `{"host":"shop.example.com","channel":"edge"}`); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, out)
	}
	rec, _ := storedShop(t, fx, rootfsShopHost)
	if rec.Runtime != provision.RuntimeRootfsV1 || rec.Hibernate == nil || *rec.Hibernate {
		t.Fatalf("stored record %+v; want rootfs-v1 with an explicit hibernate false", rec)
	}
	if rec.Region != "fleet/home" || rec.HA {
		t.Fatalf("region %q, HA %v", rec.Region, rec.HA)
	}
}

func TestRootfsCreateTakesHibernateFromTheRelease(t *testing.T) {
	fx, token := rootfsReadyFleetApp(t, "code-rfs-create-hib", true)
	if code, out := createShop(t, fx, token, `{"host":"shop.example.com"}`); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, out)
	}
	if rec, _ := storedShop(t, fx, rootfsShopHost); rec.Runtime != provision.RuntimeRootfsV1 || rec.Hibernate == nil || !*rec.Hibernate {
		t.Fatalf("stored record %+v; want rootfs-v1 with hibernate true", rec)
	}
}

func TestRootfsCreateRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(t *testing.T) (*consoleFixture, string)
		body   string
		status int
		want   string
	}{
		{"unplaced on a shared deployment", unplacedRootfsApp, `{"host":"shop.example.com"}`, http.StatusConflict, fmt.Sprintf(rootfsNotOwnBoxesMsg, "shop")},
		{"an explicit region on a shared deployment", unplacedRootfsApp, `{"host":"shop.example.com","region":"uk"}`, http.StatusConflict, fmt.Sprintf(rootfsNotOwnBoxesMsg, "shop")},
		{"pooled manifest", pooledRootfsApp, `{"host":"shop.example.com"}`, http.StatusConflict, fmt.Sprintf(rootfsPoolMsg, "shop")},
		{"no ready box on the fleet", notReadyFleetApp, `{"host":"shop.example.com"}`, http.StatusConflict, fmt.Sprintf(rootfsFleetNotReadyMsg, "home")},
		{"seeded from a sibling", readyApp, `{"host":"shop.example.com","from":{"host":"www.example.com"}}`, http.StatusUnprocessableEntity, fmt.Sprintf(rootfsSeededMsg, "shop")},
		{"imported", readyApp, `{"host":"shop.example.com","import":{"sha256":"` + strings.Repeat("a", 64) + `","bytes":1}}`, http.StatusUnprocessableEntity, fmt.Sprintf(rootfsSeededMsg, "shop")},
		// Row 3.5: a fleet-placed app's replica is refused first by the
		// door's own 400, so C10 is reached on an unplaced app, where it
		// comes before C01.
		{"replica", unplacedRootfsApp, `{"host":"shop.example.com","role":"replica","region":"uk"}`, http.StatusUnprocessableEntity, fmt.Sprintf(rootfsReplicaMsg, "shop")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx, token := tc.setup(t)
			code, out := createShop(t, fx, token, tc.body)
			if code != tc.status || errorText(out) != tc.want {
				t.Fatalf("create = %d %s; want %d %q", code, out, tc.status, tc.want)
			}
			noShopRecord(t, fx, rootfsShopHost)
		})
	}
}

// D9 and spec §5.7: a single-tenant deployment allows any box, but never a
// pool.
func TestRootfsCreateOnASingleTenantDeployment(t *testing.T) {
	fx, token := unplacedRootfsApp(t)
	fx.srv.cfg.DeploymentSingleTenant = true
	writeFleetBox(t, fx, "", "box-1", "", true, time.Now())
	if code, out := createShop(t, fx, token, `{"host":"shop.example.com"}`); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, out)
	}
	if rec, _ := storedShop(t, fx, rootfsShopHost); rec.Runtime != provision.RuntimeRootfsV1 || rec.Hibernate == nil || *rec.Hibernate || rec.Region != "" {
		t.Fatalf("stored record %+v", rec)
	}

	fx, token, _ = rootfsCreateWorld(t, "code-rfs-single-pool", func() provision.Manifest {
		m := rootfsShopManifest()
		m.Pool = "gold"
		return m
	}())
	shipShop(t, fx, false)
	fx.srv.cfg.DeploymentSingleTenant = true
	writeFleetBox(t, fx, "", "box-1", "", true, time.Now())
	code, out := createShop(t, fx, token, `{"host":"shop.example.com"}`)
	if code != http.StatusConflict || errorText(out) != fmt.Sprintf(rootfsPoolMsg, "shop") {
		t.Fatalf("pooled create = %d %s; want 409 C02", code, out)
	}
	noShopRecord(t, fx, rootfsShopHost)
}

// Row 3.3: a rootfs record is never born HA (one box per instance, C7),
// even on a single-tenant deployment whose home is an HA region, where the
// same console stamps a binary instance HA.
func TestRootfsCreateIsNeverBornHA(t *testing.T) {
	fx, token := unplacedRootfsApp(t)
	fx.srv.cfg.DeploymentSingleTenant = true
	fx.srv.cfg.HomeRegion = "ie"
	fx.srv.cfg.HARegions = []string{"ie"}
	createCapacityEvidence(t, fx.srv, "allow", nil)
	writeFleetBox(t, fx, "", "box-1", "ie", true, time.Now())
	if code, out := createShop(t, fx, token, `{"host":"shop.example.com"}`); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, out)
	}
	if rec, keys := storedShop(t, fx, rootfsShopHost); rec.Runtime != provision.RuntimeRootfsV1 || rec.HA || keys["ha"] != nil {
		t.Fatalf("stored record %+v; want rootfs-v1 and not HA", rec)
	}
	// The control: kass, a binary app, in the same HA home.
	haEmptyHomeData(t, fx.srv)
	enableInstances(t, fx, "kass", provision.Manifest{Schema: 1, App: "kass", Domain: "example.com", Channel: "stable"})
	if code, _, out := rawReq(t, http.MethodPost, instancesURL(fx, fx.sqid, "kass"), token, `{"host":"kass.example.com"}`); code != http.StatusCreated {
		t.Fatalf("kass create = %d %s", code, out)
	}
	if rec, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "kass", "kass.example.com"); err != nil || !rec.HA || rec.Runtime != "" {
		t.Fatalf("kass record %+v, %v; want binary and HA", rec, err)
	}
}

// shipBinaryRelease ships binary release v1 of shop and points edge at it.
func shipBinaryRelease(t *testing.T, fx *consoleFixture) {
	t.Helper()
	m := release.Manifest{Schema: 1, App: "shop", Version: "v1", Kind: "binary", BuiltAt: "2026-10-24T10:00:00Z",
		Artifacts: map[string]release.Artifact{"linux-amd64": {File: "shop"}}}
	if err := release.Ship(context.Background(), fx.rel, fx.sqid, m, map[string][]byte{"linux-amd64": []byte("binary v1")}); err != nil {
		t.Fatal(err)
	}
	seedChannel(t, fx, "shop", "edge", "v1")
}

// A binary app's records are minted exactly as before: no runtime and no
// hibernate key in the stored JSON, placed or not.
func TestBinaryCreateIsUnchanged(t *testing.T) {
	for _, placed := range []bool{false, true} {
		t.Run(fmt.Sprintf("placed=%v", placed), func(t *testing.T) {
			fx, token, _ := rootfsCreateWorld(t, "code-rfs-binary-create", rootfsShopManifest())
			if placed {
				placeShop(t, fx, token, "home")
			}
			shipBinaryRelease(t, fx)
			if code, out := createShop(t, fx, token, `{"host":"shop.example.com"}`); code != http.StatusCreated {
				t.Fatalf("create = %d %s", code, out)
			}
			rec, keys := storedShop(t, fx, rootfsShopHost)
			if rec.Runtime != "" || rec.Hibernate != nil || keys["runtime"] != nil || keys["hibernate"] != nil {
				t.Fatalf("stored record %+v (keys %v); want no runtime and no hibernate", rec, keys)
			}
		})
	}
}

// A static record of a rootfs app is not a process the platform starts: it
// is minted plain, and none of the rootfs refusals apply (this app is
// unplaced on a shared deployment, which C01 refuses for an instance).
func TestRootfsCreateStaticRecordStaysPlain(t *testing.T) {
	fx, token := unplacedRootfsApp(t)
	if code, out := createShop(t, fx, token, `{"host":"shop.example.com","kind":"static"}`); code != http.StatusCreated {
		t.Fatalf("static create = %d %s", code, out)
	}
	rec, keys := storedShop(t, fx, rootfsShopHost)
	if rec.Kind != "static" || rec.Runtime != "" || keys["runtime"] != nil || keys["hibernate"] != nil {
		t.Fatalf("stored record %+v; want a plain static record", rec)
	}
}

// [Whole-branch review round 2, P1] Through create and reconcile: a static
// and an upstream-backed record of a rootfs app carry no runtime by
// design, and the box's stripped-runtime backstop still mints their rows.
// A socket-backed record with no runtime (what an older console writes)
// beside them is left unmaterialized.
func TestRootfsAppPlainRecordsReachTheBox(t *testing.T) {
	fx, token := unplacedRootfsApp(t)
	letStateUpstreams(t, fx, "paul@keymail.dev") // an upstream-backed record is an operator's
	const static, upstream, stripped = "shop.example.com", "shop-api.example.com", "shop-old.example.com"
	for _, body := range []string{
		`{"host":"` + static + `","kind":"static"}`,
		`{"host":"` + upstream + `","addrs":["127.0.0.1:9000"]}`,
	} {
		if code, out := createShop(t, fx, token, body); code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", body, code, out)
		}
	}
	rec, _ := storedShop(t, fx, upstream)
	if rec.Runtime != "" || rec.DerivesPaths() {
		t.Fatalf("upstream record %+v; want plain and upstream-backed", rec)
	}
	if err := provision.CreateRecord(context.Background(), fx.rel, provision.Record{Schema: 1, Host: stripped, Slug: "old",
		App: "shop", Account: fx.sqid, Region: rec.Region, Channel: rec.Channel, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if mk, err := release.ReadAppKindMarker(context.Background(), fx.rel, fx.sqid, "shop"); err != nil || mk == nil || mk.Kind != release.KindRootfs {
		t.Fatalf("shop's kind marker = %+v, %v; want rootfs", mk, err)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	cfg := provision.ReconcileConfig{Region: rec.Region, DataDir: t.TempDir()}
	if err := provision.Reconcile(context.Background(), fx.rel, reg, cfg); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{static, upstream} {
		if got, err := reg.Get(host); err != nil || got == nil || got.Runtime != "" {
			t.Fatalf("%s's row = %+v, %v; want a plain row", host, got, err)
		}
	}
	if got, err := reg.Get(stripped); err != nil || got != nil {
		t.Fatalf("the stripped record minted %+v, %v; want no row", got, err)
	}
}

// Plans-caps 3b and 4c leave always-on rootfs instances alone (row 2.5):
// with a plan catalog on, the create still mints hibernate false.
func TestRootfsCreateUnderPlansMintsAlwaysOn(t *testing.T) {
	fx, token := rootfsReadyFleetApp(t, "code-rfs-create-plans", false)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	ops, _ := fx.st.AccountBySqid(fx.sqid)
	if _, err := fx.st.SetAccountPlan(ops.ID, "personal", nil, 0, PlanSourceOperator, nil, "r", "ops@example.com", planNow); err != nil {
		t.Fatal(err)
	}
	if code, out := createShop(t, fx, token, `{"host":"shop.example.com"}`); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, out)
	}
	if rec, _ := storedShop(t, fx, rootfsShopHost); rec.Runtime != provision.RuntimeRootfsV1 || rec.Hibernate == nil || *rec.Hibernate {
		t.Fatalf("stored record %+v", rec)
	}
}

// establishShopRootfs fixes shop's kind rootfs as a first ship does before
// it publishes: the marker only, no manifest.
func establishShopRootfs(t *testing.T, fx *consoleFixture) {
	t.Helper()
	m := release.Manifest{Schema: 1, App: "shop", Version: "r1", Kind: release.KindRootfs,
		Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile, SHA256: strings.Repeat("a", 64), Size: 1}},
		Processes: map[string]release.Process{release.ProcessWeb: {Command: []string{"/rails/bin/web"}}}}
	if err := release.EstablishFirstKind(context.Background(), fx.rel, fx.sqid, &m); err != nil {
		t.Fatal(err)
	}
}

// Astra R2 finding 2, the door's half: a first ship that has fixed the
// kind and not yet published decides the create, never binary.
func TestCreateHonoursTheMarkerOfAnUnpublishedFirstShip(t *testing.T) {
	fx, token, reg := rootfsCreateWorld(t, "code-rfs-marker-placed", rootfsShopManifest())
	placeShop(t, fx, token, "home")
	fleetBoxNow(t, fx, reg, "home", "pi-1", true)
	establishShopRootfs(t, fx)
	if code, out := createShop(t, fx, token, `{"host":"shop.example.com"}`); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, out)
	}
	if rec, _ := storedShop(t, fx, rootfsShopHost); rec.Runtime != provision.RuntimeRootfsV1 || rec.Hibernate == nil || *rec.Hibernate {
		t.Fatalf("stored record %+v", rec)
	}

	fx, token, _ = rootfsCreateWorld(t, "code-rfs-marker-unplaced", rootfsShopManifest())
	establishShopRootfs(t, fx)
	code, out := createShop(t, fx, token, `{"host":"shop.example.com"}`)
	if code != http.StatusConflict || errorText(out) != fmt.Sprintf(rootfsNotOwnBoxesMsg, "shop") {
		t.Fatalf("unplaced create = %d %s; want 409 C01", code, out)
	}
	noShopRecord(t, fx, rootfsShopHost)
}

// markerReadStore counts reads of one key.
type markerReadStore struct {
	release.Store
	key string
	n   atomic.Int32
}

func (s *markerReadStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		s.n.Add(1)
	}
	return s.Store.Get(ctx, key)
}

// raceTheFirstShip holds shop's app lock as a first rootfs ship does, runs
// create (a request to the door) until it has read shop's kind and is
// waiting for the lock, then writes the rootfs kind marker under the lock
// and lets go. It returns what create answered.
func raceTheFirstShip(t *testing.T, fx *consoleFixture, create func() string) string {
	t.Helper()
	reads := &markerReadStore{Store: fx.srv.cfg.Releases, key: release.AppKindMarkerKey(fx.sqid, "shop")}
	fx.srv.cfg.Releases = reads
	t.Cleanup(func() { fx.srv.cfg.Releases = reads.Store })
	waiting := make(chan struct{})
	var once sync.Once
	h := func(kind, key, event string) {
		if kind == "app" && key == fx.sqid+"/shop" && event == lockWaiting && reads.n.Load() > 0 {
			once.Do(func() { close(waiting) })
		}
	}
	lifetimeLockHook.Store(&h)
	t.Cleanup(func() { lifetimeLockHook.Store(nil) })
	unlock := fx.srv.lockApp(fx.sqid, "shop")
	answered := make(chan string, 1)
	go func() { answered <- create() }()
	select {
	case <-waiting:
	case <-time.After(10 * time.Second):
		unlock()
		t.Fatalf("the create never waited for the app lock after reading the kind; it answered %s", <-answered)
	}
	putKindMarker(t, fx, release.KindRootfs)
	unlock()
	lifetimeLockHook.Store(nil)
	return <-answered
}

// Row 3.2, Review Focus: a first rootfs ship that fixes an unfixed app's
// kind after the create door read it, and before the record writer took
// the app lock, never gets a binary record of a rootfs app. The writer
// reads the kind again under its lock, refuses with the door's try-again
// sentence and writes nothing; the retry mints rootfs. Both writers: the
// lifetimes-off create and the lifetime create.
func TestCreateRechecksTheFirstKindUnderTheWritersLock(t *testing.T) {
	for _, lifetimes := range []bool{false, true} {
		t.Run(fmt.Sprintf("lifetimes=%v", lifetimes), func(t *testing.T) {
			var clock *lifetimesClock
			if lifetimes {
				clock = useLifetimesClock(t)
			}
			fx, token, reg := rootfsCreateWorld(t, "code-rfs-race", rootfsShopManifest())
			placeShop(t, fx, token, "home")
			fleetBoxNow(t, fx, reg, "home", "pi-1", true)
			if lifetimes {
				turnLifetimesOn(t, fx.srv, clock)
			}
			got := raceTheFirstShip(t, fx, func() string {
				code, out := createShop(t, fx, token, `{"host":"shop.example.com"}`)
				return fmt.Sprintf("%d %s", code, errorText(out))
			})
			if want := fmt.Sprintf("%d %s", http.StatusBadGateway, "could not create the instance — try again"); got != want {
				t.Fatalf("create = %s, want %s", got, want)
			}
			noShopRecord(t, fx, rootfsShopHost)
			if code, out := createShop(t, fx, token, `{"host":"shop.example.com"}`); code != http.StatusCreated {
				t.Fatalf("retry = %d %s", code, out)
			}
			if rec, _ := storedShop(t, fx, rootfsShopHost); rec.Runtime != provision.RuntimeRootfsV1 || rec.Hibernate == nil || !*rec.Hibernate {
				t.Fatalf("retry stored %+v; want rootfs-v1 with the marker's hibernate true", rec)
			}
		})
	}
}

// The seed doors write through the same writers, so a --from create of an
// unfixed app that a first rootfs ship overtakes writes nothing either, and
// its retry is the rootfs refusal C09.
func TestSeedCreateRechecksTheFirstKindUnderTheWritersLock(t *testing.T) {
	f := newFromFixture(t, 1)
	got := raceTheFirstShip(t, f.fx, func() string {
		code, out := f.create(t, fromBody)
		return fmt.Sprintf("%d %v", code, out["error"])
	})
	if !strings.HasPrefix(got, fmt.Sprint(http.StatusBadGateway)+" ") {
		t.Fatalf("seed create = %s, want 502", got)
	}
	noShopRecord(t, f.fx, "canary.shop.example.com")
	if code, out := f.create(t, fromBody); code != http.StatusUnprocessableEntity || out["error"] != fmt.Sprintf(rootfsSeededMsg, "shop") {
		t.Fatalf("retry = %d %v; want 422 C09", code, out)
	}
}

// Astra r1 P2-1: a heartbeat that could not be read is incomplete
// evidence, never ready and never not ready: C07 at 503, on a fleet and on
// a single-tenant region, even beside a readable ready box.
func TestRootfsReadyRefusesOnAnUnreadableHeartbeat(t *testing.T) {
	fx, reg := rootfsDoorWorld(t, "code-rfs-ready-hb")
	base := fx.srv.cfg.Releases
	now := time.Now()
	registerFleetBox(t, reg, "home", "pi-1")
	registerFleetBox(t, reg, "home", "pi-2")
	writeFleetBox(t, fx, "home", "pi-2", "", false, now)
	writeFleetBox(t, fx, "", "box-2", "", false, now)
	check := func(what, placed, failKey string) {
		t.Helper()
		fx.srv.cfg.Releases = &failGetStore{Store: base, key: failKey}
		if ref := fx.srv.rootfsReadyRefusal(context.Background(), reg, placed, ""); refStatus(ref) != http.StatusServiceUnavailable || ref.Msg != rootfsReadyUnreadableMsg {
			t.Errorf("%s: %v; want 503 C07", what, ref)
		}
	}
	// Alone: the unreadable box is not "not ready".
	check("fleet, alone", "fleet/home", "fleets/home/status/boxes/pi-2.json")
	fx.srv.cfg.DeploymentSingleTenant = true
	check("region, alone", "", "status/boxes/box-2.json")
	// Beside a readable ready box.
	writeFleetBox(t, fx, "home", "pi-1", "", true, now)
	writeFleetBox(t, fx, "", "box-1", "", true, now)
	check("fleet, beside a ready box", "fleet/home", "fleets/home/status/boxes/pi-2.json")
	check("region, beside a ready box", "", "status/boxes/box-2.json")
	// Every heartbeat read: ready.
	fx.srv.cfg.Releases = base
	for _, placed := range []string{"fleet/home", ""} {
		if ref := fx.srv.rootfsReadyRefusal(context.Background(), reg, placed, ""); ref != nil {
			t.Errorf("%q, all read: %v", placed, ref)
		}
	}
}

// headReadStore counts Gets of shop's head keys on edge and, once armed,
// fails every later read of them and every listing of shop's releases.
type headReadStore struct {
	release.Store
	keys   map[string]bool
	prefix string
	gets   atomic.Int32
	failAt int32 // fail head reads after this many (0: never)
}

func (s *headReadStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.keys[key] {
		if n := s.gets.Add(1); s.failAt > 0 && n > s.failAt {
			return nil, "", errors.New("injected head read failure")
		}
	}
	return s.Store.Get(ctx, key)
}

func (s *headReadStore) List(ctx context.Context, prefix string) ([]string, error) {
	if s.failAt > 0 && strings.HasPrefix(prefix, s.prefix) {
		return nil, errors.New("injected release listing failure")
	}
	return s.Store.List(ctx, prefix)
}

// Astra r1 P2-2: a binary create reads the channel's pointer and manifest
// once, for the static and the rootfs checks together, and a read after
// that one failing does not refuse a create the first read already
// decided.
func TestBinaryCreateReadsTheHeadOnce(t *testing.T) {
	for _, failLater := range []bool{false, true} {
		t.Run(fmt.Sprintf("failLater=%v", failLater), func(t *testing.T) {
			fx, token, _ := rootfsCreateWorld(t, "code-rfs-head-once", rootfsShopManifest())
			shipBinaryRelease(t, fx)
			hs := &headReadStore{Store: fx.srv.cfg.Releases, prefix: "apps/" + fx.sqid + "/shop/releases/",
				keys: map[string]bool{release.ChannelKey(fx.sqid, "shop", "edge"): true, release.ManifestKey(fx.sqid, "shop", "v1"): true}}
			if failLater {
				hs.failAt = 2 // the pointer and the manifest, once each
			}
			fx.srv.cfg.Releases = hs
			if code, out := createShop(t, fx, token, `{"host":"shop.example.com"}`); code != http.StatusCreated {
				t.Fatalf("create = %d %s", code, out)
			}
			if n := hs.gets.Load(); n != 2 {
				t.Fatalf("the head was read %d times; want the pointer and the manifest once each", n)
			}
			fx.srv.cfg.Releases = hs.Store
			if rec, _ := storedShop(t, fx, rootfsShopHost); rec.Runtime != "" || rec.Hibernate != nil {
				t.Fatalf("stored %+v", rec)
			}
		})
	}
}

// Plan 4 Task 5: the first rootfs release of an app with binary instances.

// rootfsShipWorld is rootfsCreateWorld that also takes rootfs ships through
// the door: a scratch pool with room to spare and the ship budget lifted.
func rootfsShipWorld(t *testing.T, code string) (*consoleFixture, string, *registry.Registry) {
	t.Helper()
	fx, token, reg := rootfsCreateWorld(t, code, rootfsShopManifest())
	liftShipBudget(fx)
	scratch := filepath.Join(t.TempDir(), "scratch", "seeds")
	if err := clearSeedScratch(scratch); err != nil {
		t.Fatal(err)
	}
	fx.srv.seedScratch = newSeedScratch(scratch, func(string) (int64, error) { return 64 << 30, nil })
	return fx, token, reg
}

// shopRootfsShipParts is the request `carlos ship --rootfs` sends for
// release ver of shop.
func shopRootfsShipParts(t *testing.T, ver string, hibernate bool) []shipPart {
	t.Helper()
	img := []byte("hsqs" + ver + strings.Repeat("x", 4<<10))
	return []shipPart{rootfsMeta(t, ver, len(img), hibernate), {name: release.RootfsArtifactKey, body: img}}
}

func shopShipURL(fx *consoleFixture) string {
	return fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/shop/releases"
}

// shipRootfsThroughTheDoor ships rootfs release ver of shop through the
// ship door (Plan 1's request shape), always on.
func shipRootfsThroughTheDoor(t *testing.T, fx *consoleFixture, token, ver string) (int, map[string]any) {
	t.Helper()
	return postShip(t, shopShipURL(fx), token, shopRootfsShipParts(t, ver, false))
}

// createShopInstance creates host through the instance door, before or
// after any release; it must answer 201.
func createShopInstance(t *testing.T, fx *consoleFixture, token, body string) {
	t.Helper()
	if code, out := createShop(t, fx, token, body); code != http.StatusCreated {
		t.Fatalf("create %s = %d %s", body, code, out)
	}
}

// deleteShopInstance deletes host through the instance delete door.
func deleteShopInstance(t *testing.T, fx *consoleFixture, token, host string) {
	t.Helper()
	if code, _, raw := rawReq(t, http.MethodDelete, instancesURL(fx, fx.sqid, "shop")+"/"+host, token, ""); code/100 != 2 {
		t.Fatalf("delete %s = %d %s", host, code, raw)
	}
}

// shopFirstShipLeftNothing: no marker, no artifact and no manifest of ver.
func shopFirstShipLeftNothing(t *testing.T, fx *consoleFixture, ver string) {
	t.Helper()
	ctx := context.Background()
	if _, err := release.GetManifest(ctx, fx.rel, fx.sqid, "shop", ver); err == nil {
		t.Fatal("the refused release was stored")
	}
	if _, _, err := fx.rel.Get(ctx, release.AppKindMarkerKey(fx.sqid, "shop")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused first ship fixed the app's kind: %v", err)
	}
	if keys, err := fx.rel.List(ctx, "apps/"+fx.sqid+"/shop/releases/"); err != nil || len(keys) != 0 {
		t.Fatalf("the refused first ship wrote %v (%v)", keys, err)
	}
}

// An instance created before any release is minted binary, for ever
// (§5.0), so the app's first release may not make it a rootfs app: C11,
// nothing written, the kind marker included, so the remedy C11 names
// (delete them, ship again) works.
func TestShipFirstRootfsReleaseOverBinaryInstances(t *testing.T) {
	fx, token, _ := rootfsShipWorld(t, "code-rfs-firstship")
	createShopInstance(t, fx, token, `{"host":"shop.example.com"}`)
	if rec, _ := storedShop(t, fx, rootfsShopHost); rec.Runtime != "" {
		t.Fatalf("a create before any release minted %+v; want binary", rec)
	}
	status, body := shipRootfsThroughTheDoor(t, fx, token, "r1")
	if status != http.StatusConflict || body["error"] != fmt.Sprintf(rootfsFirstShipMsg, "shop", 1, "shop.example.com") {
		t.Fatalf("ship = %d %v", status, body)
	}
	shopFirstShipLeftNothing(t, fx, "r1")
	deleteShopInstance(t, fx, token, rootfsShopHost)
	if status, body := shipRootfsThroughTheDoor(t, fx, token, "r1"); status != http.StatusCreated {
		t.Fatalf("ship after deleting the instance = %d %v", status, body)
	}
}

// C11 counts the binary instances only, and names the first in sort order.
// A static record is not a process the platform starts, so it does not
// count.
func TestShipFirstRootfsReleaseCountsBinaryInstancesOnly(t *testing.T) {
	fx, token, _ := rootfsShipWorld(t, "code-rfs-firstship-count")
	createShopInstance(t, fx, token, `{"host":"zeta.example.com"}`)
	createShopInstance(t, fx, token, `{"host":"beta.example.com"}`)
	createShopInstance(t, fx, token, `{"host":"alpha.example.com","kind":"static"}`)
	status, body := shipRootfsThroughTheDoor(t, fx, token, "r1")
	if status != http.StatusConflict || body["error"] != fmt.Sprintf(rootfsFirstShipMsg, "shop", 2, "beta.example.com") {
		t.Fatalf("ship = %d %v", status, body)
	}
	shopFirstShipLeftNothing(t, fx, "r1")
}

func TestShipFirstRootfsReleaseWithStaticRecordsOnly(t *testing.T) {
	fx, token, _ := rootfsShipWorld(t, "code-rfs-firstship-static")
	createShopInstance(t, fx, token, `{"host":"shop.example.com","kind":"static"}`)
	if status, body := shipRootfsThroughTheDoor(t, fx, token, "r1"); status != http.StatusCreated {
		t.Fatalf("ship = %d %v", status, body)
	}
}

// Row 5.2: the count fails closed. A record that does not read could be a
// binary instance, so the first ship is refused with C79 at 503 and
// writes nothing.
func TestShipFirstRootfsReleaseRefusesOnARecordThatDoesNotRead(t *testing.T) {
	fx, token, _ := rootfsShipWorld(t, "code-rfs-firstship-unreadable")
	if _, err := fx.rel.Put(context.Background(), provision.RecordKey(fx.sqid, "shop", rootfsShopHost), []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	status, body := shipRootfsThroughTheDoor(t, fx, token, "r1")
	if status != http.StatusServiceUnavailable || body["error"] != shipKindUnchecked {
		t.Fatalf("ship = %d %v; want 503 C79", status, body)
	}
	shopFirstShipLeftNothing(t, fx, "r1")
}

// Once the app's kind is fixed, the slot leaves the ship to Plan 1's rule:
// r1 shipped and an instance made from it, r2 ships.
func TestShipLaterRootfsReleaseIsPlanOnesRule(t *testing.T) {
	fx, token, reg := rootfsShipWorld(t, "code-rfs-latership")
	placeShop(t, fx, token, "home")
	fleetBoxNow(t, fx, reg, "home", "pi-1", true)
	if status, body := shipRootfsThroughTheDoor(t, fx, token, "r1"); status != http.StatusCreated {
		t.Fatalf("ship r1 = %d %v", status, body)
	}
	createShopInstance(t, fx, token, `{"host":"shop.example.com"}`)
	if rec, _ := storedShop(t, fx, rootfsShopHost); rec.Runtime != provision.RuntimeRootfsV1 {
		t.Fatalf("instance from r1 = %+v", rec)
	}
	if status, body := shipRootfsThroughTheDoor(t, fx, token, "r2"); status != http.StatusCreated {
		t.Fatalf("ship r2 = %d %v", status, body)
	}
}

// heldWriteStore holds the first write (Put or PutFrom) of one key until
// let is closed, and logs every write's key in arrival order.
type heldWriteStore struct {
	release.Store
	key     string
	reached chan struct{} // closed when key's write arrives
	let     chan struct{}
	once    sync.Once
	mu      sync.Mutex
	log     []string
}

func newHeldWriteStore(t *testing.T, inner release.Store, key string) *heldWriteStore {
	s := &heldWriteStore{Store: inner, key: key, reached: make(chan struct{}), let: make(chan struct{})}
	t.Cleanup(s.release)
	return s
}

func (s *heldWriteStore) release() {
	select {
	case <-s.let:
	default:
		close(s.let)
	}
}

func (s *heldWriteStore) arrive(key string) {
	s.mu.Lock()
	s.log = append(s.log, key)
	s.mu.Unlock()
	if key == s.key {
		s.once.Do(func() { close(s.reached) })
		<-s.let
	}
}

// wrote reports whether a write of key has arrived.
func (s *heldWriteStore) wrote(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.log, key)
}

func (s *heldWriteStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	s.arrive(key)
	return s.Store.Put(ctx, key, body, ifMatch)
}

func (s *heldWriteStore) PutFrom(ctx context.Context, key string, body io.ReadSeeker, size int64, ifMatch string) (string, error) {
	s.arrive(key)
	return release.PutObjectFrom(ctx, s.Store, key, body, size, ifMatch)
}

// Astra R2 finding 2, the ship past its marker: a create while the first
// rootfs ship is still uploading its image (its kind marker written, its
// manifest not) reads the marker and mints rootfs, with the ship's
// hibernation, without waiting for the upload: the ship holds no lock
// through it. Then the ship publishes.
func TestCreateDuringAnUnpublishedFirstRootfsShipMintsRootfs(t *testing.T) {
	for i := range 20 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			fx, token, reg := rootfsShipWorld(t, "code-rfs-create-during-ship")
			placeShop(t, fx, token, "home")
			fleetBoxNow(t, fx, reg, "home", "pi-1", true)
			held := newHeldWriteStore(t, fx.srv.cfg.Releases, release.ArtifactKey(fx.sqid, "shop", "r1", release.RootfsArtifactFile))
			fx.srv.cfg.Releases = held
			shipped := make(chan uploadResult, 1)
			parts := shopRootfsShipParts(t, "r1", true)
			go func() { shipped <- postShipErr(shopShipURL(fx), token, parts) }()
			select {
			case <-held.reached:
			case a := <-shipped:
				t.Fatalf("the ship answered %d %v %v before uploading its image", a.status, a.out, a.err)
			case <-time.After(10 * time.Second):
				t.Fatal("the ship never reached its image upload")
			}
			if !held.wrote(release.AppKindMarkerKey(fx.sqid, "shop")) {
				t.Fatal("the ship is uploading its image with no kind marker written")
			}
			if _, err := release.GetManifest(context.Background(), fx.rel, fx.sqid, "shop", "r1"); err == nil {
				t.Fatal("the manifest is written before the image")
			}
			createShopInstance(t, fx, token, `{"host":"shop.example.com"}`)
			if rec, _ := storedShop(t, fx, rootfsShopHost); rec.Runtime != provision.RuntimeRootfsV1 || rec.Hibernate == nil || !*rec.Hibernate {
				t.Fatalf("a create during the first rootfs ship stored %+v; want rootfs-v1 with the ship's hibernate true", rec)
			}
			held.release()
			if a := <-shipped; a.err != nil || a.status != http.StatusCreated {
				t.Fatalf("ship = %d %v %v", a.status, a.out, a.err)
			}
		})
	}
}

// Astra R2 finding 2, the create inside the boundary: while a create's
// record write is in flight (its writer holds the app lock, past its
// recheck), a first rootfs ship reaches the slot and waits, writing no
// kind marker. Then the create answers 201 with a binary record (no kind
// was fixed when it was checked), and the ship counts it: 409 C11, with
// no marker, no artifact and no manifest. Both record writers.
func TestFirstRootfsShipWaitsForAnInFlightCreate(t *testing.T) {
	for _, lifetimes := range []bool{false, true} {
		t.Run(fmt.Sprintf("lifetimes=%v", lifetimes), func(t *testing.T) {
			for i := range 20 {
				t.Run(fmt.Sprint(i), func(t *testing.T) {
					firstRootfsShipWaitsForAnInFlightCreate(t, lifetimes)
				})
			}
		})
	}
}

func firstRootfsShipWaitsForAnInFlightCreate(t *testing.T, lifetimes bool) {
	var clock *lifetimesClock
	if lifetimes {
		clock = useLifetimesClock(t)
	}
	fx, token, _ := rootfsShipWorld(t, "code-rfs-ship-waits")
	if lifetimes {
		turnLifetimesOn(t, fx.srv, clock)
	}
	appKey := fx.sqid + "/shop"
	recordKey := provision.RecordKey(fx.sqid, "shop", rootfsShopHost)
	held := newHeldWriteStore(t, fx.srv.cfg.Releases, recordKey)
	fx.srv.cfg.Releases = held

	// The app lock as the hook sees it: how many hold it, and whether
	// anyone waited for it after the record write arrived.
	var holders atomic.Int32
	shipWaiting := make(chan struct{})
	var waitOnce sync.Once
	h := func(kind, key, event string) {
		if kind != "app" || key != appKey {
			return
		}
		switch event {
		case lockHeld:
			holders.Add(1)
		case lockReleased:
			holders.Add(-1)
		case lockWaiting:
			select {
			case <-held.reached:
				waitOnce.Do(func() { close(shipWaiting) })
			default:
			}
		}
	}
	lifetimeLockHook.Store(&h)
	t.Cleanup(func() { lifetimeLockHook.Store(nil) })

	created := make(chan string, 1)
	go func() {
		code, out := createShop(t, fx, token, `{"host":"shop.example.com"}`)
		created <- fmt.Sprintf("%d %s", code, out)
	}()
	select {
	case <-held.reached:
	case got := <-created:
		t.Fatalf("the create answered %s before writing its record", got)
	case <-time.After(10 * time.Second):
		t.Fatal("the create never wrote its record")
	}
	if n := holders.Load(); n != 1 {
		t.Fatalf("the create writes its record with %d holders of the app lock; want its own", n)
	}

	shipped := make(chan uploadResult, 1)
	parts := shopRootfsShipParts(t, "r1", false)
	go func() { shipped <- postShipErr(shopShipURL(fx), token, parts) }()
	select {
	case <-shipWaiting:
	case a := <-shipped:
		t.Fatalf("the ship answered %d %v %v while the create was writing; it never waited for the app lock", a.status, a.out, a.err)
	case <-time.After(10 * time.Second):
		t.Fatal("the ship never reached the first-ship slot")
	}
	// Give a ship that did not really wait the time to show it.
	time.Sleep(50 * time.Millisecond)
	if held.wrote(release.AppKindMarkerKey(fx.sqid, "shop")) {
		t.Fatal("the first ship wrote its kind marker while a create held the app lock")
	}
	select {
	case a := <-shipped:
		t.Fatalf("the ship answered %d %v %v while the create held the app lock", a.status, a.out, a.err)
	default:
	}

	held.release()
	if got := <-created; !strings.HasPrefix(got, fmt.Sprint(http.StatusCreated)+" ") {
		t.Fatalf("create = %s", got)
	}
	if rec, _ := storedShop(t, fx, rootfsShopHost); rec.Runtime != "" || rec.Hibernate != nil {
		t.Fatalf("the create stored %+v; want binary (no kind was fixed)", rec)
	}
	a := <-shipped
	if a.err != nil || a.status != http.StatusConflict || a.out["error"] != fmt.Sprintf(rootfsFirstShipMsg, "shop", 1, rootfsShopHost) {
		t.Fatalf("ship = %d %v %v; want 409 C11", a.status, a.out, a.err)
	}
	shopFirstShipLeftNothing(t, fx, "r1")
}

// ltShipReady readies l's console for rootfs ships through the door.
func ltShipReady(t *testing.T, l ltOn) {
	t.Helper()
	liftShipBudget(l.fx)
	scratch := filepath.Join(t.TempDir(), "scratch", "seeds")
	if err := clearSeedScratch(scratch); err != nil {
		t.Fatal(err)
	}
	l.fx.srv.seedScratch = newSeedScratch(scratch, func(string) (int64, error) { return 64 << 30, nil })
}

// Astra Task 5 r1 P1: a lifetime create whose slot or record write failed
// is durable as a pending allocation with a binary body, and recovery
// publishes that body later. The first rootfs ship counts it as an
// instance made before the first release: C11 naming it, nothing written.
// A restarted console's recovery then publishes the binary record, which
// the next first ship counts in its turn.
func TestFirstRootfsShipCountsAPendingAllocation(t *testing.T) {
	for _, step := range []string{"slot", "record"} {
		t.Run(step, func(t *testing.T) {
			l := newLtOn(t)
			ltShipReady(t, l)
			l.pendingCreate(t, ltOne, step)
			want := fmt.Sprintf(rootfsFirstShipMsg, ltApp, 1, ltOne)
			status, body := postShip(t, shopShipURL(l.fx), l.member, shopRootfsShipParts(t, "r1", false))
			if status != http.StatusConflict || body["error"] != want {
				t.Fatalf("first ship over a pending allocation = %d %v; want 409 C11", status, body)
			}
			shopFirstShipLeftNothing(t, l.fx, "r1")

			recoverOn(t, l.restart(t))
			oneAlloc(t, l.fx.st, ltOne, lifetimeCommitted)
			raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne)
			if rec := decodeRec(t, raw); rec.Runtime != "" || rec.Retired {
				t.Fatalf("recovery published %+v; want the allocation's binary record", rec)
			}
			status, body = postShip(t, shopShipURL(l.fx), l.member, shopRootfsShipParts(t, "r1", false))
			if status != http.StatusConflict || body["error"] != want {
				t.Fatalf("first ship after recovery = %d %v; want 409 C11", status, body)
			}
			shopFirstShipLeftNothing(t, l.fx, "r1")
		})
	}
}

// The backstop: should an app's kind be fixed rootfs past the ship's
// count (here the marker is written directly), recovery never publishes a
// pending allocation's binary body into it. A restarted console's recovery
// cancels the allocation instead, as it does one whose app is gone, and
// the hostname is free again.
func TestRecoveryCancelsABinaryAllocationOfARootfsApp(t *testing.T) {
	for _, step := range []string{"slot", "record"} {
		t.Run(step, func(t *testing.T) {
			l := newLtOn(t)
			l.pendingCreate(t, ltOne, step)
			putKindMarker(t, l.fx, release.KindRootfs)
			recoverOn(t, l.restart(t))
			if raw, _ := rawOf(t, l.fx.rel, ltApp, ltOne); raw != nil {
				if rec := decodeRec(t, raw); !rec.Retired {
					t.Fatalf("recovery published %+v into a rootfs app", rec)
				}
			}
			oneAlloc(t, l.fx.st, ltOne, lifetimeVoid)
		})
	}
}

// The allocation count fails closed: a pending allocation whose body does
// not decode could be a binary instance, so the first ship is C79 at 503
// and writes nothing.
func TestFirstRootfsShipRefusesOnAnAllocationThatDoesNotRead(t *testing.T) {
	l := newLtOn(t)
	ltShipReady(t, l)
	if err := l.fx.st.BeginAllocation(Allocation{OpID: "op-unreadable", Account: "bab", App: ltApp, Host: ltOne,
		Incarnation: 1, Body: []byte("{not json")}); err != nil {
		t.Fatal(err)
	}
	status, body := postShip(t, shopShipURL(l.fx), l.member, shopRootfsShipParts(t, "r1", false))
	if status != http.StatusServiceUnavailable || body["error"] != shipKindUnchecked {
		t.Fatalf("ship = %d %v; want 503 C79", status, body)
	}
	shopFirstShipLeftNothing(t, l.fx, "r1")
}

// ---- Plan 4 Task 6: the list carries runtime and workers ----

// rootfsSecondHost is a second shop instance: the control row a tenant arm
// checks its workers do arrive for, so an arm cannot pass on a list that
// carries no workers at all.
const rootfsSecondHost = "two.example.com"

// writeFleetBoxReport writes a fresh, ready heartbeat for label on fleet,
// on the rootfs floor, carrying ro as its rollout report.
func writeFleetBoxReport(t *testing.T, fx *consoleFixture, fleet, label string, ro *status.RolloutReport) {
	t.Helper()
	b := status.Box{GeneratedAt: time.Now(), Label: label,
		Metrics: &status.BoxMetrics{Layout: &status.LayoutReport{Mode: "nested"}, RootfsReady: true,
			Release: "v" + release.RootfsLifecycleFloor.String(), Rollout: ro}}
	if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/"+fleet+"/"), b); err != nil {
		t.Fatal(err)
	}
}

// rootfsListedRows lists shop's instances through the list door: each
// record's raw keys, by host.
func rootfsListedRows(t *testing.T, fx *consoleFixture, token string) map[string]map[string]json.RawMessage {
	t.Helper()
	code, _, raw := rawReq(t, http.MethodGet, instancesURL(fx, fx.sqid, "shop"), token, "")
	if code != http.StatusOK {
		t.Fatalf("list = %d %s", code, raw)
	}
	var out struct {
		Instances []map[string]json.RawMessage `json:"instances"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("list body %s: %v", raw, err)
	}
	rows := map[string]map[string]json.RawMessage{}
	for _, r := range out.Instances {
		var host string
		if err := json.Unmarshal(r["host"], &host); err != nil {
			t.Fatalf("row %v: %v", r, err)
		}
		rows[host] = r
	}
	return rows
}

// rootfsRowRollout is a listed row's rollout object's raw keys, nil when the
// row has none.
func rootfsRowRollout(t *testing.T, rows map[string]map[string]json.RawMessage, host string) map[string]json.RawMessage {
	t.Helper()
	row, ok := rows[host]
	if !ok {
		t.Fatalf("no listed row for %s in %v", host, rows)
	}
	raw, ok := row["rollout"]
	if !ok {
		return nil
	}
	var ro map[string]json.RawMessage
	if err := json.Unmarshal(raw, &ro); err != nil {
		t.Fatalf("%s rollout %s: %v", host, raw, err)
	}
	return ro
}

// createShops creates shop's instances hosts through the door.
func createShops(t *testing.T, fx *consoleFixture, token string, hosts ...string) {
	t.Helper()
	for _, h := range hosts {
		if code, out := createShop(t, fx, token, `{"host":"`+h+`"}`); code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", h, code, out)
		}
	}
}

const rootfsBothWorkers = `[{"name":"mailer","state":"running"},{"name":"worker","state":"restarting"}]`

func TestInstanceListCarriesRuntimeAndWorkers(t *testing.T) {
	fx, token := rootfsReadyFleetApp(t, "code-rfs-list-workers", false)
	createShops(t, fx, token, rootfsShopHost)
	writeFleetBoxReport(t, fx, "home", "pi-1", &status.RolloutReport{Hosts: map[string]status.HostRollout{
		rootfsShopHost: {Account: fx.sqid, App: "shop", Installed: "r1", Awake: true, Workers: []status.WorkerState{
			{Name: "mailer", State: "running"}, {Name: "worker", State: "restarting", Restarts: 0}}},
	}})
	rows := rootfsListedRows(t, fx, token)
	row := rows[rootfsShopHost]
	if got := string(row["runtime"]); got != `"rootfs-v1"` {
		t.Errorf("runtime = %s, want \"rootfs-v1\"", got)
	}
	if got := string(row["hibernate"]); got != `false` {
		t.Errorf("hibernate = %s, want false", got)
	}
	ro := rootfsRowRollout(t, rows, rootfsShopHost)
	if ro == nil {
		t.Fatalf("no rollout on %s: %v", rootfsShopHost, row)
	}
	if got := string(ro["workers"]); got != rootfsBothWorkers {
		t.Fatalf("rollout.workers = %s, want %s", got, rootfsBothWorkers)
	}
}

// Review Focus 4 [pf 4.18]: a worker report crosses into this app's list
// only under the rollout view's tenant check. Every arm also has the control
// host two.example.com, reported for this account and app with a worker, so
// each arm proves the workers do reach the list where they belong.
func TestInstanceListWorkersStayInTheirTenant(t *testing.T) {
	control := func(fx *consoleFixture) status.HostRollout {
		return status.HostRollout{Account: fx.sqid, App: "shop", Installed: "r1", Awake: true,
			Workers: []status.WorkerState{{Name: "worker", State: "running"}}}
	}
	const controlWorkers = `[{"name":"worker","state":"running"}]`
	hostile := []status.WorkerState{{Name: "mailer", State: "running"}, {Name: "worker", State: "running"}}
	checkControl := func(t *testing.T, rows map[string]map[string]json.RawMessage) {
		t.Helper()
		ro := rootfsRowRollout(t, rows, rootfsSecondHost)
		if ro == nil || string(ro["workers"]) != controlWorkers {
			t.Fatalf("control %s rollout = %s, want workers %s", rootfsSecondHost, rows[rootfsSecondHost]["rollout"], controlWorkers)
		}
	}
	noRollout := func(t *testing.T, rows map[string]map[string]json.RawMessage) {
		t.Helper()
		if ro := rootfsRowRollout(t, rows, rootfsShopHost); ro != nil {
			t.Fatalf("%s carries another tenant's rollout: %s", rootfsShopHost, rows[rootfsShopHost]["rollout"])
		}
	}

	// (i) This account's own fleet box tags this host with another app, or
	// another account: not this record's report.
	for _, c := range []struct{ name, code, acct, app string }{
		{"another app", "code-rfs-tenant-app", "", "other"},
		{"another account", "code-rfs-tenant-acct", "zzz", "shop"},
	} {
		t.Run("tags/"+c.name, func(t *testing.T) {
			fx, token := rootfsReadyFleetApp(t, c.code, false)
			createShops(t, fx, token, rootfsShopHost, rootfsSecondHost)
			acct := c.acct
			if acct == "" {
				acct = fx.sqid
			}
			writeFleetBoxReport(t, fx, "home", "pi-1", &status.RolloutReport{Hosts: map[string]status.HostRollout{
				rootfsShopHost:   {Account: acct, App: c.app, Installed: "r1", Awake: true, Workers: hostile},
				rootfsSecondHost: control(fx),
			}})
			rows := rootfsListedRows(t, fx, token)
			noRollout(t, rows)
			checkControl(t, rows)
		})
	}

	// (ii) Another account's fleet has a fresh box whose report tags this
	// host with this account and app: a fleet this account does not own is
	// never read, whatever its reports say.
	t.Run("foreign fleet", func(t *testing.T) {
		fx, token := rootfsReadyFleetApp(t, "code-rfs-tenant-fleet", false)
		createShops(t, fx, token, rootfsShopHost, rootfsSecondHost)
		reg := openTestReg(t, fx)
		t.Cleanup(func() { reg.Close() })
		registerFleetBox(t, reg, "theirs", "theirs-1")
		writeFleetBoxReport(t, fx, "theirs", "theirs-1", &status.RolloutReport{Hosts: map[string]status.HostRollout{
			rootfsShopHost: {Account: fx.sqid, App: "shop", Installed: "r1", Awake: true, Workers: hostile},
		}})
		writeFleetBoxReport(t, fx, "home", "pi-1", &status.RolloutReport{Hosts: map[string]status.HostRollout{
			rootfsSecondHost: control(fx),
		}})
		rows := rootfsListedRows(t, fx, token)
		noRollout(t, rows)
		checkControl(t, rows)
	})

	// (iii) This account's fleet box cannot arm its scheduler: the hosts it
	// serves get the refused view, which has no tenant to check, so it never
	// carries workers; the held host it reports keeps its tenant-tagged view
	// and its workers.
	t.Run("refused view", func(t *testing.T) {
		fx, token := rootfsReadyFleetApp(t, "code-rfs-tenant-refused", false)
		createShops(t, fx, token, rootfsShopHost, rootfsSecondHost)
		b := status.Box{GeneratedAt: time.Now(), Label: "pi-1",
			Metrics: &status.BoxMetrics{Layout: &status.LayoutReport{Mode: "nested"}, RootfsReady: true,
				Release:       "v" + release.RootfsLifecycleFloor.String(),
				RouteVersions: map[string]string{rootfsShopHost: "r1", rootfsSecondHost: "r1"},
				Rollout: &status.RolloutReport{Unavailable: "no-cgroup-delegation", FailureBook: "honoured",
					Hosts: map[string]status.HostRollout{rootfsSecondHost: control(fx)}}}}
		if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/home/"), b); err != nil {
			t.Fatal(err)
		}
		rows := rootfsListedRows(t, fx, token)
		ro := rootfsRowRollout(t, rows, rootfsShopHost)
		if ro == nil || string(ro["unavailable"]) != `"no-cgroup-delegation"` || string(ro["box"]) != `"pi-1"` {
			t.Fatalf("%s rollout = %s, want the refused view from pi-1", rootfsShopHost, rows[rootfsShopHost]["rollout"])
		}
		if w, ok := ro["workers"]; ok {
			t.Fatalf("the refused view of %s carries workers %s", rootfsShopHost, w)
		}
		checkControl(t, rows)
	})
}
