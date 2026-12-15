package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// #892 S2 Task 2: the fleet sizes (4g to 192g) at every console door, with
// one fit predicate (sizeFits) and one app-wide destination gate
// (appDestinationRefusal). Apps shop and blog, fleets under neutral names,
// hosts under example.com.

const (
	c01 = "%s leaves too little memory on %s. choose a smaller size"
	c02 = "%s is only for apps on your own fleet. choose xlarge or smaller"
)

// fleetMemBeat writes box's heartbeat on fleet: fresh, at every floor the
// doors ask (release.FleetSizesFloor, the highest), reporting mib of memory (0:
// no total) and, when committed is not nil, that committed figure.
func fleetMemBeat(t *testing.T, fx *consoleFixture, fleet, box string, mib int64, committed *int64) {
	t.Helper()
	m := &status.BoxMetrics{Layout: &status.LayoutReport{Mode: "nested"}, RootfsReady: true,
		Release: release.FleetSizesFloor, PrevRelease: "none"}
	if mib > 0 {
		total, avail := mib<<20, (mib/2)<<20
		m.MemTotalBytes, m.MemAvailBytes = &total, &avail
	}
	m.SizeCommittedMiB = committed
	b := status.Box{Label: box, GeneratedAt: time.Now(), Metrics: m}
	if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/"+fleet+"/"), b); err != nil {
		t.Fatal(err)
	}
}

// putShopPolicy signs p as shop's policy in the bucket, replacing any.
func putShopPolicy(t *testing.T, fx *consoleFixture, p apppolicy.Policy) {
	t.Helper()
	_, cur, _ := fx.rel.Get(context.Background(), apppolicy.Key(fx.sqid, "shop"))
	old, _, _ := apppolicy.Get(context.Background(), fx.rel, fx.pub, fx.sqid, "shop", time.Now())
	p.V, p.Account, p.App, p.SignedAt, p.Revision = 1, fx.sqid, "shop", time.Now(), 1
	if old != nil {
		p.Revision = old.Revision + 1
	}
	if _, err := apppolicy.PutIfMatchETag(context.Background(), fx.rel, fx.priv, p, cur); err != nil {
		t.Fatal(err)
	}
}

// fleetRec is shop's record of host placed on fleet, labelled to box when
// box is not "", stored in the bucket.
func fleetRec(t *testing.T, fx *consoleFixture, host, fleet, box string) provision.Record {
	t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.Split(host, ".")[0], App: "shop", Account: fx.sqid,
		Region: registry.PlacementTarget(fleet), FleetBox: box, Channel: "stable", CreatedAt: time.Now().UTC().Truncate(time.Second)}
	if err := provision.CreateRecord(context.Background(), fx.rel, rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// fleetSizesConsole puts fx's console at release.FleetSizesFloor, which
// every fleet size needs (#892 S2 Task 3).
func fleetSizesConsole(fx *consoleFixture) {
	fx.srv.consoleBuild = release.FleetSizesFloor
}

func wantFleetRefusal(t *testing.T, what string, got *doorRefusal, status int, msg string) {
	t.Helper()
	if got == nil || got.Status != status || got.Msg != msg {
		t.Fatalf("%s = %+v; want %d %q", what, got, status, msg)
	}
}

func TestFleetSizeDoorBudget(t *testing.T) {
	t.Parallel()
	// The predicate at the budget's edge, both arms of max(1 GiB, total/8):
	// up to 8 GiB the reserve is 1 GiB (5120 MiB gives 4096, 7168 gives
	// 6144); above it an eighth (9363 MiB gives 8192.6, 9362 gives 8191.75).
	for _, tc := range []struct {
		size  string
		total int64
		ok    bool
	}{
		{"4g", 5120, true}, {"4g", 5119, false},
		{"6g", 7168, true}, {"6g", 7167, false},
		{"8g", 9363, true}, {"8g", 9362, false},
		{"6g", 8192, true}, {"8g", 8192, false},
		{"24g", 32768, true}, {"32g", 32768, false},
	} {
		boxes := []sizeBox{{Box: "bx-1", TotalMiB: tc.total, fleet: "fx"}}
		got := fleetSizeRefusal(boxes, true, true, mustSize(t, tc.size))
		if tc.ok && got != nil {
			t.Fatalf("%s on %d MiB = %+v; want allowed", tc.size, tc.total, got)
		}
		if !tc.ok {
			wantFleetRefusal(t, tc.size, got, http.StatusConflict, fmt.Sprintf(c01, tc.size, "bx-1"))
		}
		if sizeFits(tc.total, mustSize(t, tc.size)) != tc.ok {
			t.Fatalf("sizeFits(%d, %s) = %v; want %v", tc.total, tc.size, !tc.ok, tc.ok)
		}
	}

	// Through the policy door: an owned fleet of 8 GiB boxes takes 6g as
	// the default size and as an override, and refuses 8g.
	fx := newPolicyFx(t, "code-fs-budget")
	fleetSizesConsole(fx.consoleFixture)
	sizeFleet(t, fx.consoleFixture, "fx", fx.sqid, "bx-1")
	fleetMemBeat(t, fx.consoleFixture, "fx", "bx-1", 8192, nil)
	if err := fx.st.SetAppPlacement(OpsAccountID, "shop", registry.PlacementTarget("fx")); err != nil {
		t.Fatal(err)
	}
	r := fx.mustPut(t, "shop", `{"default_size":"6g"}`, policyCreate)
	fleetRec(t, fx.consoleFixture, shopHost, "fx", "")
	r = fx.mustPut(t, "shop", `{"size":{"host":"shop-a.example.com","value":"6g"}}`, policyIfMatch(r.ETag))
	st, _, out := fx.put(t, "shop", `{"default_size":"8g"}`, policyIfMatch(r.ETag))
	if st != http.StatusConflict || errorOf(t, out) != "8g leaves too little memory on bx-1. choose a smaller size" {
		t.Fatalf("8g on an 8 GiB box = %d %s; want 409 PS-2-C01", st, out)
	}
}

func TestFleetSizeSharedRefused(t *testing.T) {
	t.Parallel()
	fx, acct := sizeFx(t)
	fleetSizesConsole(fx)
	putSizeReport(t, fx.rel, "annie", "", time.Now(), nil)
	putSizeEdges(t, fx.rel, "annie", 65536, 0)
	sizeFleet(t, fx, "fx", fx.sqid, "bx-1")
	sizeFleet(t, fx, "fy", "zzz", "by-1")
	fleetMemBeat(t, fx, "fx", "bx-1", 16384, nil)
	fleetMemBeat(t, fx, "fy", "by-1", 16384, nil)
	onFleet := provision.Record{Host: shopHost, App: "shop", Account: fx.sqid, Region: registry.PlacementTarget("fx")}
	platform := provision.Record{Host: "shop-b.example.com", App: "shop", Account: fx.sqid}
	external := onFleet
	external.Addr = "192.0.2.10:8080"
	foreign := onFleet
	foreign.Region = registry.PlacementTarget("fy")
	shared := fmt.Sprintf(c02, "6g")
	for name, recs := range map[string][]provision.Record{
		"platform route": {platform},
		"external route": {external},
		"mixed":          {onFleet, platform},
		"no records":     nil,
		"foreign fleet":  {foreign},
	} {
		wantFleetRefusal(t, name, checkSizes(t, fx.srv, acct, recs, "6g")["6g"], http.StatusConflict, shared)
	}
	if r := checkSizes(t, fx.srv, acct, []provision.Record{onFleet}, "6g")["6g"]; r != nil {
		t.Fatalf("6g on the owned fleet's 16 GiB box = %+v; want allowed", r)
	}

	// The quarter rule still judges xlarge on a fleet box (R12).
	fleetMemBeat(t, fx, "fx", "bx-1", 7990, nil)
	if r := checkSizes(t, fx.srv, acct, []provision.Record{onFleet}, "xlarge")["xlarge"]; r == nil || !strings.Contains(r.Msg, "more than a quarter of the memory on bx-1 (7990 MiB)") {
		t.Fatalf("xlarge on 7990 MiB = %+v; want the quarter rule", r)
	}
	fleetMemBeat(t, fx, "fx", "bx-1", 16384, nil)
	if r := checkSizes(t, fx.srv, acct, []provision.Record{onFleet}, "xlarge")["xlarge"]; r != nil {
		t.Fatalf("xlarge on 16384 MiB = %+v; want allowed", r)
	}
}

// D7: every active roster row is a possible destination, spare or not, and
// the smallest decides.
func TestFleetSizeSpareBoxCounts(t *testing.T) {
	t.Parallel()
	fx, acct := sizeFx(t)
	fleetSizesConsole(fx)
	sizeFleet(t, fx, "fx", fx.sqid, "bx-1", "bx-2")
	fleetMemBeat(t, fx, "fx", "bx-1", 32768, nil)
	fleetMemBeat(t, fx, "fx", "bx-2", 8192, nil)
	recs := []provision.Record{fleetRec(t, fx, shopHost, "fx", "bx-1")}
	got := checkSizes(t, fx.srv, acct, recs, "12g", "6g")
	wantFleetRefusal(t, "12g with an 8 GiB spare", got["12g"], http.StatusConflict, "12g leaves too little memory on bx-2. choose a smaller size")
	if got["6g"] != nil {
		t.Fatalf("6g with an 8 GiB spare = %+v; want allowed", got["6g"])
	}
}

func TestFleetSizeIncompleteFailsClosed(t *testing.T) {
	t.Parallel()
	fx, acct := sizeFx(t)
	fleetSizesConsole(fx)
	sizeFleet(t, fx, "fx", fx.sqid, "bx-1", "bx-2")
	fleetMemBeat(t, fx, "fx", "bx-1", 32768, nil)
	fleetMemBeat(t, fx, "fx", "bx-2", 0, nil) // no memory report
	recs := []provision.Record{fleetRec(t, fx, shopHost, "fx", "bx-1")}
	wantFleetRefusal(t, "4g with bx-2's total unknown", checkSizes(t, fx.srv, acct, recs, "4g")["4g"], http.StatusConflict,
		"bx-2 does not publish its memory total, so only small and standard can be set. upgrade the box, then try again")

	fleetMemBeat(t, fx, "fx", "bx-2", 32768, nil)
	putFixtureObject(t, fx.rel, "fleets/fx/status/boxes/zed.json", []byte("{not json"))
	wantFleetRefusal(t, "4g with an unreadable report", checkSizes(t, fx.srv, acct, recs, "4g")["4g"], http.StatusServiceUnavailable,
		"could not read every box's memory total, so only small and standard can be set. try again in a minute")
}

// Placement at a fleet size: a box without room is not a candidate, a
// copy already serving there keeps serving and the pass reports itself
// blocked (SR-4-C86), and the policy's size stays as it is.
func TestFleetPlacementShortfall(t *testing.T) {
	fx, _, reg := replicaPlacementWorld(t)
	fleetSizesConsole(fx)
	registerFleetBox(t, reg, "pi", "pi-3")
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g"})
	sizedBeat(t, fx, "pi-1", 32768)
	sizedBeat(t, fx, "pi-2", 16384)
	sizedBeat(t, fx, "pi-3", 16384)
	v, err := fx.srv.loadFleetView(context.Background(), "pi")
	if err != nil {
		t.Fatal(err)
	}
	cands, err := replicaCandidates(*shopRec(t, fx, "a.example.com"), v, 2, "16g")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cands {
		if c.Eligible != (c.Label == "pi-1") {
			t.Fatalf("16g candidates %+v; want pi-1 alone (16 GiB boxes give 14336 MiB)", cands)
		}
	}
	err = fx.srv.reconcileReplicaFleet(context.Background(), "pi", v, time.Now())
	if err == nil || !strings.Contains(err.Error(), "placement blocked: pi-2 has no room left for this instance's copies (2 asked)") {
		t.Fatalf("placement = %v; want SR-4-C86 naming pi-2", err)
	}
	if b := shopRec(t, fx, "b.example.com"); b.ReplicaAssignment != nil || b.FleetBox != "pi-2" {
		t.Fatalf("b moved off its serving box: %+v %q", b.ReplicaAssignment, b.FleetBox)
	}
	if p, _, err := apppolicy.Get(context.Background(), fx.rel, fx.pub, fx.sqid, "shop", time.Now()); err != nil || p.DefaultSize != "16g" {
		t.Fatalf("policy after placement = %+v, %v; want 16g kept", p, err)
	}
}

func TestFleetSizeCreateChecked(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-fs-create", "pi-1", "pi-2")
	fleetSizesConsole(fx)
	fleetMemBeat(t, fx, "pi", "pi-1", 32768, nil)
	fleetMemBeat(t, fx, "pi", "pi-2", 8192, nil)
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "12g"})
	code, out := createShop(t, fx, token, `{"host":"c.example.com"}`)
	want := "shop uses size 12g, which needs a fleet of your own whose every box has room for it. choose such a fleet, or set a size of xlarge or smaller first"
	if code != http.StatusConflict || errorOf(t, out) != want {
		t.Fatalf("create of a 12g app with an 8 GiB box = %d %s; want 409 PS-2-C14", code, out)
	}
	if _, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "shop", "c.example.com"); err == nil {
		t.Fatal("a refused create wrote its record")
	}
	fleetMemBeat(t, fx, "pi", "pi-2", 32768, nil)
	createShopAt(t, fx, token, "c.example.com")
}

// TestFleetSizeCreateReadsPublished (Astra final re-review P1): the create
// door reads the app's published policy whatever the console's own row
// says. A bucket-only 12g policy (no row, never listed by the re-sign
// pass) and a settled row naming no fleet size under a newer 12g in the
// bucket each refuse the create with PS-2-C14, with one policy GET and
// before any record write.
func TestFleetSizeCreateReadsPublished(t *testing.T) {
	want := "shop uses size 12g, which needs a fleet of your own whose every box has room for it. choose such a fleet, or set a size of xlarge or smaller first"
	for _, c := range []struct {
		name, code string
		seed       func(t *testing.T, fx *consoleFixture)
	}{
		{"bucket-only policy, no row", "code-fs-pub-1", func(t *testing.T, fx *consoleFixture) {
			putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "12g"})
		}},
		{"stale settled row", "code-fs-pub-2", func(t *testing.T, fx *consoleFixture) {
			ctx := context.Background()
			putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "xlarge"})
			wire, etag, err := fx.rel.Get(ctx, apppolicy.Key(fx.sqid, "shop"))
			if err != nil {
				t.Fatal(err)
			}
			acct, err := fx.st.AccountBySqid(fx.sqid)
			if err != nil || acct == nil {
				t.Fatalf("account %s: %v", fx.sqid, err)
			}
			if err := fx.st.AdoptAppPolicyContext(ctx, acct.ID, "shop", 1, wire, etag); err != nil {
				t.Fatal(err)
			}
			if row, err := fx.st.AppPolicyRecordContext(ctx, acct.ID, "shop"); err != nil || row.Pending || row.SyncedETag == "" {
				t.Fatalf("row not settled: %+v %v", row, err)
			}
			// Another writer's newer revision the row does not know.
			putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "12g"})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, token, _ := fleetBoxWorld(t, c.code, "pi-1", "pi-2")
			fleetSizesConsole(fx)
			fleetMemBeat(t, fx, "pi", "pi-1", 32768, nil)
			fleetMemBeat(t, fx, "pi", "pi-2", 8192, nil)
			c.seed(t, fx)
			fx.srv.policyStateMu.Lock()
			discovered := len(fx.srv.policyDiscovered)
			fx.srv.policyStateMu.Unlock()
			if discovered != 0 {
				t.Fatal("fixture: the re-sign pass already discovered the policy")
			}
			cs := newCountStore(fx.rel)
			fx.srv.cfg.Releases = cs
			code, out := createShop(t, fx, token, `{"host":"c.example.com"}`)
			fx.srv.cfg.Releases = fx.rel
			if code != http.StatusConflict || errorOf(t, out) != want {
				t.Fatalf("create = %d %s; want 409 PS-2-C14", code, out)
			}
			if n := cs.gets[apppolicy.Key(fx.sqid, "shop")]; n != 1 {
				t.Errorf("policy GETs %d, want 1", n)
			}
			if n := cs.recordPuts(); n != 0 {
				t.Errorf("a refused create wrote %d records", n)
			}
			if _, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "shop", "c.example.com"); err == nil {
				t.Fatal("a refused create wrote its record")
			}
		})
	}
}

func TestFleetSizeCopiesDoor(t *testing.T) {
	fx, token := copiesWorld(t)
	fleetSizesConsole(fx)
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "12g"})
	sizedBeat(t, fx, "pi-1", 32768)
	sizedBeat(t, fx, "pi-2", 8192)
	want := "2 copies need 2 boxes with room for size 12g. this fleet has 1. choose a smaller size"
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != http.StatusConflict || !strings.Contains(out, want) {
		t.Fatalf("copies 2 at 12g with an 8 GiB box: %d %s", code, out)
	}
	// The app-wide gate: b runs at xlarge, which an 8 GiB box holds, but
	// a's 12g override keeps that box from every instance of the app.
	a := shopRec(t, fx, "a.example.com")
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "xlarge", Sizes: map[string]apppolicy.SizeOverride{a.Host: {Size: "12g", CreatedAt: a.CreatedAt}}})
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != http.StatusConflict || !strings.Contains(out, "this fleet has 1") {
		t.Fatalf("copies 2 with a's 12g override and an 8 GiB box: %d %s", code, out)
	}
	sizedBeat(t, fx, "pi-2", 32768)
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != http.StatusOK {
		t.Fatalf("copies 2 at 12g on two 32 GiB boxes: %d %s", code, out)
	}
}

func TestFleetSizeOverrideAppWide(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-fs-appwide")
	fleetSizesConsole(fx.consoleFixture)
	putSizeReport(t, fx.rel, "annie", "", time.Now(), nil)
	putSizeEdges(t, fx.rel, "annie", 65536, 0)
	sizeFleet(t, fx.consoleFixture, "fx", fx.sqid, "bx-1")
	fleetMemBeat(t, fx.consoleFixture, "fx", "bx-1", 8192, nil)
	fleetRec(t, fx.consoleFixture, shopHost, "fx", "")
	sizeRecord(t, fx.rel, fx.sqid, "shop", "shop-b.example.com", "")
	st, _, out := fx.put(t, "shop", `{"size":{"host":"shop-a.example.com","value":"4g"}}`, policyCreate)
	if st != http.StatusConflict || errorOf(t, out) != "4g is only for apps on your own fleet. choose xlarge or smaller" {
		t.Fatalf("4g on A with B on the platform = %d %s; want 409 PS-2-C02", st, out)
	}
	fx.noObject(t, "shop")

	// appFleetSize: the largest fleet size, stale overrides included.
	p := apppolicy.Policy{DefaultSize: "6g", Sizes: map[string]apppolicy.SizeOverride{
		"gone.example.com": {Size: "24g", CreatedAt: time.Unix(1, 0)}, shopHost: {Size: "xlarge"}}}
	if sz, ok := appFleetSize(p); !ok || sz.Name != "24g" {
		t.Fatalf("appFleetSize = %v, %v; want 24g from the stale override", sz.Name, ok)
	}
	if _, ok := appFleetSize(apppolicy.Policy{DefaultSize: "xlarge"}); ok {
		t.Fatal("appFleetSize found a fleet size in xlarge")
	}
}

func TestFleetSizeCommittedWarns(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-fs-warn")
	fleetSizesConsole(fx.consoleFixture)
	sizeFleet(t, fx.consoleFixture, "fx", fx.sqid, "bx-1")
	fleetRec(t, fx.consoleFixture, shopHost, "fx", "bx-1")
	set := func(etag, value string) policyReply {
		t.Helper()
		hdr := policyCreate
		if etag != "" {
			hdr = policyIfMatch(etag)
		}
		return fx.mustPut(t, "shop", `{"size":{"host":"shop-a.example.com","value":"`+value+`"}}`, hdr)
	}
	committed := int64(20480)
	fleetMemBeat(t, fx.consoleFixture, "fx", "bx-1", 32768, &committed)
	r := set("", "12g")
	want := []string{"warning: sizes on bx-1 may now add up to 32768 MiB, more than the 28672 MiB it can give. an instance there may run out of memory"}
	if !slices.Equal(r.Warnings, want) {
		t.Fatalf("warnings at 20480 + 12288 = %q; want %q", r.Warnings, want)
	}
	r = set(r.ETag, "default")
	committed = 4096
	fleetMemBeat(t, fx.consoleFixture, "fx", "bx-1", 32768, &committed)
	if r = set(r.ETag, "12g"); len(r.Warnings) != 0 {
		t.Fatalf("warnings at 4096 + 12288 = %q; want none", r.Warnings)
	}
	r = set(r.ETag, "default")
	fleetMemBeat(t, fx.consoleFixture, "fx", "bx-1", 32768, nil)
	if r = set(r.ETag, "12g"); len(r.Warnings) != 0 {
		t.Fatalf("warnings with no committed figure = %q; want none", r.Warnings)
	}
	raw, _ := json.Marshal(r)
	if strings.Contains(string(raw), `"warnings"`) {
		t.Fatalf("a reply with no warning carries the field: %s", raw)
	}

	// An unlabelled instance runs on every box of its fleet (provisioning's
	// ownsRecord), so it counts on each of them (review round 1).
	ux := newPolicyFx(t, "code-fs-warn-unlabelled")
	fleetSizesConsole(ux.consoleFixture)
	sizeFleet(t, ux.consoleFixture, "fx", ux.sqid, "bx-1")
	fleetRec(t, ux.consoleFixture, shopHost, "fx", "")
	committed = 20480
	fleetMemBeat(t, ux.consoleFixture, "fx", "bx-1", 32768, &committed)
	r = ux.mustPut(t, "shop", `{"size":{"host":"shop-a.example.com","value":"12g"}}`, policyCreate)
	if !slices.Equal(r.Warnings, want) {
		t.Fatalf("warnings for an unlabelled instance at 20480 + 12288 = %q; want %q", r.Warnings, want)
	}
}

// Controller ruling, review round 1: a fleet size with no possible
// destination box (an owned fleet with no active box) fails closed.
func TestFleetSizeEmptyFleetRefused(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-fs-empty")
	fleetSizesConsole(fx.consoleFixture)
	sizeFleet(t, fx.consoleFixture, "fx", fx.sqid)
	if err := fx.st.SetAppPlacement(OpsAccountID, "shop", registry.PlacementTarget("fx")); err != nil {
		t.Fatal(err)
	}
	st, _, out := fx.put(t, "shop", `{"default_size":"6g"}`, policyCreate)
	if st != http.StatusServiceUnavailable || errorOf(t, out) != "could not read every box's memory total, so only small and standard can be set. try again in a minute" {
		t.Fatalf("6g on a fleet with no box = %d %s; want 503 sizeUnreadMsg", st, out)
	}
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil {
		t.Fatal(err)
	}
	putShopPolicy(t, fx.consoleFixture, apppolicy.Policy{DefaultSize: "6g"})
	wantFleetRefusal(t, "a move to a fleet with no box", fx.srv.appTargetRefusal(context.Background(), acct, "shop", registry.PlacementTarget("fx")),
		http.StatusConflict, "shop uses size 6g, which needs a fleet of your own whose every box has room for it. choose such a fleet, or set a size of xlarge or smaller first")
}

// Review round 1: every destination gate takes the larger requirement of
// the recorded policy and the published one, so a write whose publication
// was interrupted neither unlocks a move (a decrease) nor goes unenforced
// (an increase).
func TestFleetSizeInterruptedPublication(t *testing.T) {
	t.Parallel()
	c14 := "shop uses size 12g, which needs a fleet of your own whose every box has room for it. choose such a fleet, or set a size of xlarge or smaller first"
	for _, tc := range []struct {
		name               string
		recorded, bucketed string
		refused            bool
	}{
		{"increase pending", "12g", "xlarge", true},
		{"decrease pending", "xlarge", "12g", true},
		{"both xlarge", "xlarge", "xlarge", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newPolicyFx(t, "code-fs-pub-"+strings.ReplaceAll(tc.name, " ", "-"))
			fleetSizesConsole(fx.consoleFixture)
			sizeFleet(t, fx.consoleFixture, "fx", fx.sqid, "bx-1")
			fleetMemBeat(t, fx.consoleFixture, "fx", "bx-1", 32768, nil)
			if err := fx.st.SetAppPlacement(OpsAccountID, "shop", registry.PlacementTarget("fx")); err != nil {
				t.Fatal(err)
			}
			fleetRec(t, fx.consoleFixture, shopHost, "fx", "")
			// Revision 1 publishes what the bucket keeps; revision 2 is
			// recorded, then its publication is undone: the bucket goes back
			// to revision 1, as a failed publish leaves it.
			r := fx.mustPut(t, "shop", `{"default_size":"`+tc.bucketed+`"}`, policyCreate)
			rev1, _, _ := fx.stored(t, "shop")
			fx.mustPut(t, "shop", `{"default_size":"`+tc.recorded+`"}`, policyIfMatch(r.ETag))
			_, cur, _ := fx.rel.Get(context.Background(), apppolicy.Key(fx.sqid, "shop"))
			if _, err := apppolicy.PutIfMatchETag(context.Background(), fx.rel, fx.priv, rev1, cur); err != nil {
				t.Fatal(err)
			}
			if row := fx.row(t, "shop"); row.Revision < 2 {
				t.Fatalf("recorded revision %d; want the unpublished write recorded", row.Revision)
			}
			acct, err := fx.st.AccountBySqid(fx.sqid)
			if err != nil {
				t.Fatal(err)
			}
			got := fx.srv.appTargetRefusal(context.Background(), acct, "shop", "")
			if !tc.refused {
				if got != nil {
					t.Fatalf("a move of an xlarge app = %+v; want allowed", got)
				}
				return
			}
			wantFleetRefusal(t, "a move to the platform", got, http.StatusConflict, c14)
		})
	}
}

// Review round 1: the policy door and the place door serialize on the
// app's name lock, in both orders, so a fleet size never lands on records
// a concurrent move put where it does not fit.
func TestFleetSizePolicyAndPlaceSerialize(t *testing.T) {
	setup := func(t *testing.T, code string) (*consoleFixture, string) {
		t.Helper()
		fx, token, _ := fleetBoxWorld(t, code, "pi-1")
		fleetSizesConsole(fx)
		fleetMemBeat(t, fx, "pi", "pi-1", 32768, nil)
		sizeFleet(t, fx, "small", fx.sqid, "sm-1")
		fleetMemBeat(t, fx, "small", "sm-1", 8192, nil)
		putFleetRecord(t, fx, "shop", "a.example.com", nil)
		return fx, token
	}
	put := func(fx *consoleFixture, token string) (int, string) {
		code, _, out := policyReq(t, fx, http.MethodPut, "shop", token, `{"default_size":"12g"}`, policyCreate)
		return code, out
	}
	place := func(fx *consoleFixture, token string) (int, string) {
		code, _, out := rawReq(t, http.MethodPost, placeURL(fx, "shop"), token, `{"target":"fleet/small"}`)
		return code, out
	}
	type result struct {
		code int
		out  string
	}

	t.Run("policy first", func(t *testing.T) {
		fx, token := setup(t, "code-fs-ser-policy")
		checked, release := make(chan struct{}), make(chan struct{})
		fx.srv.replicaFloorHooks.policyAfterSizeCheck = func(string, string) { close(checked); <-release }
		putDone := make(chan result, 1)
		go func() { c, o := put(fx, token); putDone <- result{c, o} }()
		<-checked // the policy door holds the lock, its 12g checked against pi
		waiting := make(chan struct{})
		var once sync.Once
		fx.st.setAppNameWaiting(func(int64, string) { once.Do(func() { close(waiting) }) })
		placeDone := make(chan result, 1)
		go func() { c, o := place(fx, token); placeDone <- result{c, o} }()
		<-waiting // the place door waits for the name lock
		close(release)
		if r := <-putDone; r.code != http.StatusOK {
			t.Fatalf("policy PUT = %d %s", r.code, r.out)
		}
		want := "shop uses size 12g, which needs a fleet of your own whose every box has room for it. choose such a fleet, or set a size of xlarge or smaller first"
		if r := <-placeDone; r.code != http.StatusConflict || errorOf(t, r.out) != want {
			t.Fatalf("place after the 12g policy = %d %s; want 409 PS-2-C14", r.code, r.out)
		}
		if rec := shopRec(t, fx, "a.example.com"); rec.Region != "fleet/pi" {
			t.Fatalf("the record moved to %q", rec.Region)
		}
	})

	t.Run("place first", func(t *testing.T) {
		fx, token := setup(t, "code-fs-ser-place")
		checked, release := make(chan struct{}), make(chan struct{})
		fx.srv.replicaFloorHooks.placeAfterCheck = func(string, string) { close(checked); <-release }
		placeDone := make(chan result, 1)
		go func() { c, o := place(fx, token); placeDone <- result{c, o} }()
		<-checked // the place door holds the name lock, its move checked
		waiting := make(chan struct{})
		fx.srv.policyBeforeLock = func(string, string) { close(waiting) }
		putDone := make(chan result, 1)
		go func() { c, o := put(fx, token); putDone <- result{c, o} }()
		<-waiting
		close(release)
		if r := <-placeDone; r.code != http.StatusOK {
			t.Fatalf("place = %d %s", r.code, r.out)
		}
		if r := <-putDone; r.code != http.StatusConflict || errorOf(t, r.out) != "12g leaves too little memory on sm-1. choose a smaller size" {
			t.Fatalf("12g after the move to small = %d %s; want 409 PS-2-C01 naming sm-1", r.code, r.out)
		}
		if rec := shopRec(t, fx, "a.example.com"); rec.Region != "fleet/small" {
			t.Fatalf("the record is at %q; want fleet/small", rec.Region)
		}
	})
}

func TestFleetSizedAppMoveRefused(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-fs-move", "pi-1")
	fleetSizesConsole(fx)
	fleetMemBeat(t, fx, "pi", "pi-1", 16384, nil)
	sizeFleet(t, fx, "tiny", fx.sqid, "tn-1")
	fleetMemBeat(t, fx, "tiny", "tn-1", 4096, nil)
	sizeFleet(t, fx, "big", fx.sqid, "bg-1")
	fleetMemBeat(t, fx, "big", "bg-1", 16384, nil)
	putFleetRecord(t, fx, "shop", "a.example.com", nil)
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "6g"})
	place := func(target string) (int, string) {
		code, _, out := rawReq(t, http.MethodPost, placeURL(fx, "shop"), token, `{"target":"`+target+`"}`)
		return code, out
	}
	want := "shop uses size 6g, which needs a fleet of your own whose every box has room for it. choose such a fleet, or set a size of xlarge or smaller first"
	for _, target := range []string{"", "fleet/tiny"} {
		if code, out := place(target); code != http.StatusConflict || errorOf(t, out) != want {
			t.Fatalf("place a 6g app at %q = %d %s; want 409 PS-2-C14", target, code, out)
		}
		if r := shopRec(t, fx, "a.example.com"); r.Region != "fleet/pi" {
			t.Fatalf("a refused move changed the record's region to %q", r.Region)
		}
	}
	if code, out := place("fleet/big"); code != http.StatusOK {
		t.Fatalf("place a 6g app on 16 GiB boxes = %d %s", code, out)
	}
	if r := shopRec(t, fx, "a.example.com"); r.Region != "fleet/big" {
		t.Fatalf("the move left the record at %q", r.Region)
	}
	// xlarge moves as today, onto a 4 GiB box too.
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "xlarge"})
	if code, out := place("fleet/tiny"); code != http.StatusOK {
		t.Fatalf("place an xlarge app on fleet tiny = %d %s", code, out)
	}
}

// Through the real drain and relabel worker: a box that joins a fleet too
// small for the app's largest fleet size is never chosen for any instance
// of the app, whatever that instance's own size.
func TestFleetRelabelSkipsUnfit(t *testing.T) {
	world := func(t *testing.T, code string, policy func(a provision.Record) apppolicy.Policy) (*consoleFixture, *registry.Registry) {
		t.Helper()
		fx, _, reg := fleetBoxWorld(t, code, "pi-1", "pi-2")
		fleetSizesConsole(fx)
		registerFleetBox(t, reg, "pi", "pi-3")
		fleetMemBeat(t, fx, "pi", "pi-1", 32768, nil)
		fleetMemBeat(t, fx, "pi", "pi-2", 32768, nil)
		fleetMemBeat(t, fx, "pi", "pi-3", 8192, nil) // joined late, holds nothing
		placeBlog(t, fx)
		putFleetRecord(t, fx, "blog", "c.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
		putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
		putFleetRecord(t, fx, "shop", "b.example.com", func(r *provision.Record) { r.FleetBox = "pi-2" })
		putShopPolicy(t, fx, policy(*shopRec(t, fx, "a.example.com")))
		return fx, reg
	}
	override := func(a provision.Record) apppolicy.Policy {
		return apppolicy.Policy{DefaultSize: "xlarge", Sizes: map[string]apppolicy.SizeOverride{a.Host: {Size: "12g", CreatedAt: a.CreatedAt}}}
	}
	stale := func(provision.Record) apppolicy.Policy {
		return apppolicy.Policy{DefaultSize: "xlarge", Sizes: map[string]apppolicy.SizeOverride{"gone.example.com": {Size: "12g", CreatedAt: time.Unix(1, 0)}}}
	}
	plain := func(provision.Record) apppolicy.Policy { return apppolicy.Policy{DefaultSize: "xlarge"} }

	for name, policy := range map[string]func(provision.Record) apppolicy.Policy{"override": override, "stale override": stale} {
		t.Run("drain "+name, func(t *testing.T) {
			fx, reg := world(t, "code-fs-drain-"+strings.ReplaceAll(name, " ", "-"), policy)
			fleetMemBeat(t, fx, "pi", "pi-1", 8192, nil)
			stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-2", nil)
			if err != nil || !slices.Equal(stuck, []string{"shop"}) {
				t.Fatalf("drain with no box fit for 12g = %v, %v; want shop stranded", stuck, err)
			}
			if b := boxRow(t, reg, "pi-2"); b.DrainingSince != 0 {
				t.Fatal("a refused drain marked pi-2 draining")
			}
			fleetMemBeat(t, fx, "pi", "pi-1", 32768, nil)
			if stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-2", nil); err != nil || len(stuck) != 0 {
				t.Fatalf("drain = %v, %v", stuck, err)
			}
			if b := shopRec(t, fx, "b.example.com"); b.FleetBox != "pi-1" {
				t.Fatalf("b drained to %q; want pi-1, never the 8 GiB pi-3", b.FleetBox)
			}
		})
		t.Run("relabel "+name, func(t *testing.T) {
			fx, _ := world(t, "code-fs-relabel-"+strings.ReplaceAll(name, " ", "-"), policy)
			beat(t, fx, "pi-2", time.Now().Add(-2*time.Hour), nil) // lost
			relabelPass(t, fx)
			if b := shopRec(t, fx, "b.example.com"); b.FleetBox != "pi-1" {
				t.Fatalf("b relabelled to %q; want pi-1, never the 8 GiB pi-3", b.FleetBox)
			}
		})
	}
	t.Run("no fleet size", func(t *testing.T) {
		fx, _ := world(t, "code-fs-drain-plain", plain)
		if stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-2", nil); err != nil || len(stuck) != 0 {
			t.Fatalf("drain = %v, %v", stuck, err)
		}
		if b := shopRec(t, fx, "b.example.com"); b.FleetBox != "pi-3" {
			t.Fatalf("b drained to %q; want pi-3, the least loaded, as today", b.FleetBox)
		}
	})
}
