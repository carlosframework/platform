package provision

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// The forward phase of the hub's instance pass (fleet public routes spec
// §4.3, Task 10). Fixtures: accounts bah (id 7, owner of fleet home) and baj
// (id 8, owner of fleet away), real sqids from domains.Sqid, so every record
// below is one ParseRecordKey accepts and the scan really reads; the hub's
// own region is uk.

const (
	fwdOwnerID  int64 = 7
	fwdSecondID int64 = 8
)

// fwdSetup writes both accounts and an app manifest for each app the tests
// use, and asserts the sqids are the ones the controller bound (bah, baj).
func fwdSetup(t *testing.T, s release.Store) (bah, baj string) {
	t.Helper()
	bah = writeAccountManifest(t, s, fwdOwnerID, "Shop owner")
	baj = writeAccountManifest(t, s, fwdSecondID, "Second account")
	if bah != "bah" || baj != "baj" || bah != domains.Sqid(fwdOwnerID) {
		t.Fatalf("fixture: sqids are %q and %q, want bah and baj", bah, baj)
	}
	for _, acct := range []string{bah, baj} {
		for _, app := range []string{"shop", "shop2", "x", "blog", "prod", "new"} {
			if err := PutManifest(ctx, s, acct, app, Manifest{Schema: 1, App: app, Domain: "example.com", Seed: []string{"seed"}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	return bah, baj
}

func fwdRecord(acct, app, host, region string) Record {
	return Record{Schema: 1, Host: host, Slug: strings.SplitN(host, ".", 2)[0], App: app,
		Account: acct, Region: region, Channel: "stable", CreatedAt: time.Now()}
}

func mustCreate(t *testing.T, s release.Store, recs ...Record) {
	t.Helper()
	for _, rec := range recs {
		if err := CreateRecord(ctx, s, rec); err != nil {
			t.Fatalf("create %s: %v", rec.Host, err)
		}
	}
}

// hubCfg is a hub's pass: region uk, the shared pool, owners as given.
func hubCfg(owners map[string]string) ReconcileConfig {
	return ReconcileConfig{Region: "uk", DataDir: "/data",
		FleetOwners: func() (map[string]string, error) { return owners, nil }}
}

func mustPass(t *testing.T, s release.Store, reg *registry.Registry, cfg ReconcileConfig) {
	t.Helper()
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
}

func getRow(t *testing.T, reg *registry.Registry, host string) *registry.Route {
	t.Helper()
	rt, err := reg.Get(host)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func wantNoRow(t *testing.T, reg *registry.Registry, host, why string) {
	t.Helper()
	if rt := getRow(t, reg, host); rt != nil {
		t.Errorf("%s: a row at %s: %+v", why, host, *rt)
	}
}

func wantForward(t *testing.T, reg *registry.Registry, rec Record) registry.Route {
	t.Helper()
	rt := getRow(t, reg, rec.Host)
	if rt == nil {
		t.Fatalf("no forward row at %s", rec.Host)
	}
	got := *rt
	got.CreatedAt = 0
	want := forwardRowFor(rec)
	if want.FleetLabel == "" {
		got.FleetBox = "" // the binding's, not the record's
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("forward row at %s:\n got %+v\nwant %+v", rec.Host, got, want)
	}
	return *rt
}

// fwdLog sends the standard logger to a buffer for the test.
func fwdLog(t *testing.T) *lockedBuf {
	t.Helper()
	b := &lockedBuf{}
	log.SetOutput(b)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return b
}

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// take returns what was logged since the last take and empties the buffer.
func (l *lockedBuf) take() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.b.String()
	l.b.Reset()
	return s
}

// failGetStore fails every read of one key, the way a half-broken bucket
// would; everything else reads normally.
type failGetStore struct {
	release.Store
	key string
}

func (f failGetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == f.key {
		return nil, "", errors.New("injected read failure")
	}
	return f.Store.Get(ctx, key)
}

// Step 3's owner rule: a row only for a record of the fleet's owner, on a
// fleet the hub knows, that is not a replica and names no pool, whose host no
// other record names. Every refusal is logged once per host per pass (R3
// P2-3: Task 13's witness observes the owner-mismatch line).
func TestForwardPhaseMintsForTheFleetOwnerOnly(t *testing.T) {
	s := dirStore(t)
	bah, baj := fwdSetup(t, s)
	shop := fwdRecord(bah, "shop", "shop.example.com", "fleet/home")
	away := fwdRecord(bah, "shop2", "shop2.example.com", "fleet/away")
	nowhere := fwdRecord(bah, "x", "x.example.com", "fleet/nowhere")
	replica := fwdRecord(bah, "shop", "replica.example.com", "fleet/home")
	replica.Role = "replica"
	pooled := fwdRecord(bah, "shop", "pool.example.com", "fleet/home")
	pooled.Pool = "p1"
	// A collision: the same host as an in-scope record of another app.
	clashFleet := fwdRecord(bah, "shop", "clash.example.com", "fleet/home")
	clashHere := fwdRecord(baj, "blog", "clash.example.com", "uk")
	mustCreate(t, s, shop, away, nowhere, replica, pooled, clashFleet, clashHere)

	reg := regWith(t)
	logs := fwdLog(t)
	cfg := hubCfg(map[string]string{"home": bah, "away": baj})
	for pass := 1; pass <= 2; pass++ {
		mustPass(t, s, reg, cfg)
		out := logs.take()
		wantForward(t, reg, shop)
		// Minted on the first pass; a current row is not written again.
		wrote := strings.Count(out, "provision: forward shop.example.com: minted") +
			strings.Count(out, "provision: forward shop.example.com: rewritten")
		if want := map[int]int{1: 1, 2: 0}[pass]; wrote != want {
			t.Errorf("pass %d: the row was written %d times, want %d; log:\n%s", pass, wrote, want, out)
		}
		for _, c := range []struct{ host, line string }{
			{away.Host, `provision: forward shop2.example.com: refused: account "bah" does not own fleet "away"`},
			{nowhere.Host, `provision: forward x.example.com: refused: fleet "nowhere" is not in this hub's fleets table`},
			{replica.Host, `provision: forward replica.example.com: refused: a replica record is never forwarded`},
			{pooled.Host, `provision: forward pool.example.com: refused: the record names pool "p1"`},
			{clashFleet.Host, fwdCollisionLine(clashFleet.Host)},
		} {
			wantNoRow(t, reg, c.host, "pass "+fmt.Sprint(pass))
			if n := strings.Count(out, c.line); n != 1 {
				t.Errorf("pass %d: %q logged %d times, want once; log:\n%s", pass, c.line, n, out)
			}
		}
		// The collision is logged once per host per pass: by the instance
		// pass, not again by the forward phase.
		if strings.Contains(out, "provision: forward clash.example.com:") {
			t.Errorf("pass %d: the forward phase logged the collision too; log:\n%s", pass, out)
		}
	}
}

func fwdCollisionLine(host string) string {
	return "provision: " + host + ": a fleet record names this host too; neither an instance row nor a forward row is minted on this hub"
}

// Spec §4.3's collision rule, "given neither" (controller ruling, Task 10
// fix round 1, P2): armed (FleetOwners set), a host both an in-scope
// record and a fleet record name gets neither row on the hub, and an
// instance row already there is kept as it is (the record stays in the
// pass's record set, so the removal phase sees it; the mint loop only
// skips it). Dormant (FleetOwners nil), the instance pass is today's.
func TestForwardCollisionGivesNeither(t *testing.T) {
	s := dirStore(t)
	bah, baj := fwdSetup(t, s)
	here := fwdRecord(baj, "blog", "clash.example.com", "uk")
	fresh := fwdRecord(baj, "blog", "fresh.example.com", "uk")
	mustCreate(t, s, here)
	armed := hubCfg(map[string]string{"home": bah})

	reg := regWith(t)
	mustPass(t, s, reg, armed) // no collision yet: the instance row
	before := getRow(t, reg, here.Host)
	if before == nil || before.Kind != "instance" {
		t.Fatalf("fixture: no instance row: %+v", before)
	}
	mustCreate(t, s, fresh,
		fwdRecord(bah, "shop", here.Host, "fleet/home"),
		fwdRecord(bah, "shop", fresh.Host, "fleet/home"))

	logs := fwdLog(t)
	for pass := 1; pass <= 2; pass++ {
		mustPass(t, s, reg, armed)
		out := logs.take()
		if got := getRow(t, reg, here.Host); got == nil || *got != *before {
			t.Errorf("armed, pass %d: the existing instance row at a colliding host = %+v, want it kept as it was", pass, got)
		}
		wantNoRow(t, reg, fresh.Host, "armed: a new colliding host")
		for _, h := range []string{here.Host, fresh.Host} {
			if n := strings.Count(out, fwdCollisionLine(h)); n != 1 {
				t.Errorf("armed, pass %d: the collision at %s logged %d times, want once; log:\n%s", pass, h, n, out)
			}
		}
	}

	t.Run("dormant", func(t *testing.T) {
		reg := regWith(t)
		logs := fwdLog(t)
		mustPass(t, s, reg, ReconcileConfig{Region: "uk", DataDir: "/data"})
		for _, rec := range []Record{here, fresh} {
			if rt := getRow(t, reg, rec.Host); rt == nil || rt.Kind != "instance" || rt.Account != baj {
				t.Errorf("dormant: %s row = %+v, want today's instance row", rec.Host, rt)
			}
		}
		if out := logs.take(); strings.Contains(out, "a fleet record names this host too") {
			t.Errorf("dormant: a collision was logged:\n%s", out)
		}
	})
}

// A listed record whose GET fails disputes its host (Task 10 fix round 1,
// P1): the readable fleet record at the same host gets no forward row, and
// an existing forward row there is not rewritten, while a host with no
// unreadable record beside it is (the positive control).
func TestForwardPhaseUnreadableRecordDisputesItsHost(t *testing.T) {
	s := dirStore(t)
	bah, baj := fwdSetup(t, s)
	held := fwdRecord(bah, "shop", "shop.example.com", "fleet/home")
	control := fwdRecord(bah, "blog", "blog.example.com", "fleet/home")
	mustCreate(t, s, held, control)
	owners := map[string]string{"home": bah, "away": bah}
	reg := regWith(t)
	mustPass(t, s, reg, hubCfg(owners))
	before := wantForward(t, reg, held)
	wantForward(t, reg, control)

	// Both move to away (a rewrite is due), and another account's records
	// name the held host and a new one; their GETs fail.
	for _, r := range []Record{held, control} {
		if err := SetRecordRegion(ctx, s, bah, r.App, r.Host, "fleet/away"); err != nil {
			t.Fatal(err)
		}
	}
	control.Region = "fleet/away"
	newHost := fwdRecord(bah, "x", "new.example.com", "fleet/away")
	mustCreate(t, s, newHost,
		fwdRecord(baj, "shop", held.Host, "uk"),
		fwdRecord(baj, "x", newHost.Host, "uk"))
	broken := failGetStore{failGetStore{s, RecordKey(baj, "shop", held.Host)}, RecordKey(baj, "x", newHost.Host)}
	mustPass(t, broken, reg, hubCfg(owners))
	if got := getRow(t, reg, held.Host); got == nil || *got != before {
		t.Errorf("the forward row at a host with an unreadable record was rewritten: %+v, want %+v", got, before)
	}
	wantNoRow(t, reg, newHost.Host, "a host with an unreadable record")
	wantForward(t, reg, control) // rewritten: nothing unreadable names its host
}

// FleetOwners nil (not a hub): nothing minted, an existing forward row
// retired on a whole pass. A read error from FleetOwners stops the phase
// for the pass. Claims on: the phase does nothing and logs once.
func TestForwardPhaseIsInertWithoutOwners(t *testing.T) {
	s := dirStore(t)
	bah, _ := fwdSetup(t, s)
	shop := fwdRecord(bah, "shop", "shop.example.com", "fleet/home")
	mustCreate(t, s, shop)
	old := forwardRowFor(fwdRecord(bah, "shop", "gone.example.com", "fleet/home"))

	t.Run("not a hub", func(t *testing.T) {
		reg := regWith(t)
		if err := reg.PutForward(old); err != nil {
			t.Fatal(err)
		}
		// A partial pass first: nothing retired.
		mustPass(t, failGetStore{s, RecordKey(bah, "shop", shop.Host)}, reg, ReconcileConfig{Region: "uk", DataDir: "/data"})
		if getRow(t, reg, old.Host) == nil {
			t.Fatal("a partial pass retired a forward row")
		}
		mustPass(t, s, reg, ReconcileConfig{Region: "uk", DataDir: "/data"})
		wantNoRow(t, reg, shop.Host, "not a hub")
		wantNoRow(t, reg, old.Host, "a whole pass on a box that is not the hub")
	})
	t.Run("owners unreadable", func(t *testing.T) {
		reg := regWith(t)
		if err := reg.PutForward(old); err != nil {
			t.Fatal(err)
		}
		logs := fwdLog(t)
		cfg := ReconcileConfig{Region: "uk", DataDir: "/data",
			FleetOwners: func() (map[string]string, error) { return nil, errors.New("fleets table locked") }}
		mustPass(t, s, reg, cfg)
		wantNoRow(t, reg, shop.Host, "owners unreadable")
		if getRow(t, reg, old.Host) == nil {
			t.Error("owners unreadable: a forward row was retired")
		}
		if !strings.Contains(logs.take(), "provision: forward phase skipped this pass: the hub's fleets could not be read: fleets table locked") {
			t.Error("owners unreadable: not logged")
		}
	})
	t.Run("claims on", func(t *testing.T) {
		reg := regWith(t)
		if err := reg.PutForward(old); err != nil {
			t.Fatal(err)
		}
		logs := fwdLog(t)
		cfg := hubCfg(map[string]string{"home": bah})
		cfg.ClaimEnabled = true
		cfg.ClaimRetire = func(context.Context, registry.Route) error { return nil }
		for pass := 1; pass <= 2; pass++ {
			mustPass(t, s, reg, cfg)
			wantNoRow(t, reg, shop.Host, "claims on")
			if getRow(t, reg, old.Host) == nil {
				t.Fatal("claims on: a forward row was retired")
			}
			if n := strings.Count(logs.take(), "provision: forward phase off: host claims are on"); n != 1 {
				t.Errorf("claims on, pass %d: logged %d times, want once", pass, n)
			}
		}
	})
}

// Step 3's trash answers: removable retires, declineMint alone keeps an
// existing row and mints nothing.
func TestForwardPhaseTrashDecisions(t *testing.T) {
	priv, pub := releaseKeys(t)
	s := dirStore(t)
	bah, _ := fwdSetup(t, s)
	trashed := fwdRecord(bah, "shop", "shop.example.com", "fleet/home")
	prod := fwdRecord(bah, "prod", "prod.example.com", "fleet/home")
	blind := fwdRecord(bah, "blog", "blog.example.com", "fleet/home")
	mustCreate(t, s, trashed, prod, blind)
	reg := regWith(t)
	cfg := hubCfg(map[string]string{"home": bah})
	cfg.ReleasePub = pub
	mustPass(t, s, reg, cfg)
	for _, rec := range []Record{trashed, prod, blind} {
		wantForward(t, reg, rec)
	}

	// The flag goes on first: SetProduction refuses a trashed app.
	if err := release.SetProduction(ctx, s, priv, bah, "prod", true, "owner@example.com"); err != nil {
		t.Fatal(err)
	}
	for _, app := range []string{"shop", "prod"} {
		if err := release.TrashApp(ctx, s, bah, app, "owner@example.com", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	// blog's marker will not read; a new record for an app whose marker
	// will not read either is never minted.
	fresh := fwdRecord(bah, "new", "new.example.com", "fleet/home")
	mustCreate(t, s, fresh)
	broken := failGetStore{failGetStore{s, release.AppTombstoneKey(bah, "blog")}, release.AppTombstoneKey(bah, "new")}

	for pass := 1; pass <= 2; pass++ {
		mustPass(t, broken, reg, cfg)
		wantNoRow(t, reg, trashed.Host, "trashed, production clear")
		wantForward(t, reg, prod)  // trashed but flagged production: kept
		wantForward(t, reg, blind) // marker unreadable: kept
		wantNoRow(t, reg, fresh.Host, "marker unreadable, new record")
	}
}

// Step 5: no retirement unless the scan was whole and nothing failed to
// read, and over a record view snapshot, only what the bucket confirms.
func TestForwardPhaseRetiresOnlyOnAWholePass(t *testing.T) {
	s := dirStore(t)
	bah, _ := fwdSetup(t, s)
	v := staleView(t, s) // before any record: its snapshots lack every record below
	shop := fwdRecord(bah, "shop", "shop.example.com", "fleet/home")
	other := fwdRecord(bah, "blog", "blog.example.com", "fleet/home")
	mustCreate(t, s, shop, other)
	reg := regWith(t)
	cfg := hubCfg(map[string]string{"home": bah})
	mustPass(t, s, reg, cfg)
	wantForward(t, reg, shop)
	wantForward(t, reg, other)

	// Over a snapshot missing both records while the bucket holds them: kept.
	sn := completeSnapshot(t, v)
	if recs, err := ListAllRecords(ctx, sn.Store(s)); err != nil || len(recs) != 0 {
		t.Fatalf("fixture: the snapshot has records %v, %v; it should lack both", recs, err)
	}
	mustPass(t, sn.Store(s), reg, cfg)
	wantForward(t, reg, shop)
	wantForward(t, reg, other)

	// The record goes while another will not read: kept.
	if err := DeleteRecord(ctx, s, bah, "shop", shop.Host); err != nil {
		t.Fatal(err)
	}
	mustPass(t, failGetStore{s, RecordKey(bah, "blog", other.Host)}, reg, cfg)
	wantForward(t, reg, shop)

	// The next whole pass, over the snapshot (the bucket confirms): retired.
	mustPass(t, completeSnapshot(t, v).Store(s), reg, cfg)
	wantNoRow(t, reg, shop.Host, "a whole pass after the record went")
	wantForward(t, reg, other)
}

// Step 4: a non-forward row at the host stays exactly as it is, and the
// host is reported once per pass.
func TestForwardPhaseLeavesAHeldHostAndReportsIt(t *testing.T) {
	s := dirStore(t)
	bah, _ := fwdSetup(t, s)
	hand := registry.Route{Host: "shop.example.com", Kind: "instance", App: "shop", Account: bah,
		Socket: "/run/carlos/hand.sock", Status: "ready"}
	placed := registry.Route{Host: "shop2.example.com", Slug: "shop2", Kind: "instance", App: "shop2",
		Account: bah, Region: "fleet/home", Channel: "stable", Socket: "/run/carlos/shop2.example.com.sock",
		DBPath: "/data/shop2.example.com.db", Provisioned: true, Hibernate: true, Status: "ready"}
	reg := regWith(t, hand, placed)
	mustCreate(t, s,
		fwdRecord(bah, "shop", hand.Host, "fleet/home"),
		fwdRecord(bah, "shop2", placed.Host, "fleet/home"))
	before, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	logs := fwdLog(t)
	cfg := hubCfg(map[string]string{"home": bah})
	for pass := 1; pass <= 2; pass++ {
		mustPass(t, s, reg, cfg)
		out := logs.take()
		for _, host := range []string{hand.Host, placed.Host} {
			line := "provision: forward " + host + ": not minted: another row holds the host"
			if n := strings.Count(out, line); n != 1 {
				t.Errorf("pass %d: %q logged %d times, want once; log:\n%s", pass, line, n, out)
			}
		}
	}
	after, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("held rows changed:\nbefore %+v\nafter  %+v", before, after)
	}
}

// Spec §4.6 (preflight 1.13, 4.7): an app placed from the platform onto a
// fleet while the hub held its instance row takes two passes. Pass 1: the
// forward phase finds the instance row and reports the host; the instance
// pass then retires that row as record gone. Pass 2 mints.
func TestForwardPhasePlatformToFleetTakesTwoPasses(t *testing.T) {
	s := dirStore(t)
	bah, _ := fwdSetup(t, s)
	rec := fwdRecord(bah, "shop", "shop.example.com", "uk")
	mustCreate(t, s, rec)
	reg := regWith(t)
	cfg := hubCfg(map[string]string{"home": bah})
	mustPass(t, s, reg, cfg)
	if rt := getRow(t, reg, rec.Host); rt == nil || rt.Kind != "instance" {
		t.Fatalf("fixture: no instance row: %+v", rt)
	}
	if err := SetRecordRegion(ctx, s, bah, "shop", rec.Host, "fleet/home"); err != nil {
		t.Fatal(err)
	}
	rec.Region = "fleet/home"

	logs := fwdLog(t)
	mustPass(t, s, reg, cfg)
	wantNoRow(t, reg, rec.Host, "pass 1: the instance row retired, no forward row yet")
	if n := strings.Count(logs.take(), "provision: forward shop.example.com: not minted: another row holds the host"); n != 1 {
		t.Errorf("pass 1: held host logged %d times, want once", n)
	}
	mustPass(t, s, reg, cfg)
	wantForward(t, reg, rec)
}

// §4.6's moves: fleet to fleet of the same account rewrites the row and
// clears its binding; fleet to this box's region retires it and the instance
// pass mints the real row in the same pass.
func TestForwardPhaseMovesBetweenFleetsAndBack(t *testing.T) {
	s := dirStore(t)
	bah, _ := fwdSetup(t, s)
	rec := fwdRecord(bah, "shop", "shop.example.com", "fleet/home")
	mustCreate(t, s, rec)
	reg := regWith(t)
	for _, f := range []string{"home", "away"} {
		if _, err := reg.CreateFleet(registry.Fleet{Name: f, Account: bah}); err != nil {
			t.Fatal(err)
		}
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: f, Label: "box-1", TokenHash: strings.Repeat("a", 64), Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	cfg := hubCfg(map[string]string{"home": bah, "away": bah})
	mustPass(t, s, reg, cfg)
	wantForward(t, reg, rec)
	if ok, err := reg.SetFleetBoxIf(rec.Host, "home", "box-1"); err != nil || !ok {
		t.Fatalf("fixture: binding not stamped: %v %v", ok, err)
	}
	if rt := getRow(t, reg, rec.Host); rt.FleetBox != "box-1" {
		t.Fatalf("fixture: FleetBox = %q", rt.FleetBox)
	}

	if err := SetRecordRegion(ctx, s, bah, "shop", rec.Host, "fleet/away"); err != nil {
		t.Fatal(err)
	}
	rec.Region = "fleet/away"
	mustPass(t, s, reg, cfg)
	if got := wantForward(t, reg, rec); got.FleetBox != "" {
		t.Errorf("moved to fleet away: FleetBox = %q, want cleared", got.FleetBox)
	}

	if err := SetRecordRegion(ctx, s, bah, "shop", rec.Host, "uk"); err != nil {
		t.Fatal(err)
	}
	mustPass(t, s, reg, cfg)
	rt := getRow(t, reg, rec.Host)
	if rt == nil || rt.IsForward() || rt.Kind != "instance" || rt.Region != "uk" {
		t.Fatalf("back on the platform: row = %+v, want the instance row minted in the same pass", rt)
	}
}

// §4.6: the fleet's owner changes, or the fleet row goes: the pass retires
// the row (the edge has already stopped serving it).
func TestForwardPhaseOwnerChangeRetires(t *testing.T) {
	s := dirStore(t)
	bah, baj := fwdSetup(t, s)
	rec := fwdRecord(bah, "shop", "shop.example.com", "fleet/home")
	mustCreate(t, s, rec)
	for _, after := range []map[string]string{{"home": baj}, {"away": bah}} {
		reg := regWith(t)
		mustPass(t, s, reg, hubCfg(map[string]string{"home": bah}))
		wantForward(t, reg, rec)
		mustPass(t, s, reg, hubCfg(after))
		wantNoRow(t, reg, rec.Host, fmt.Sprintf("owners now %v", after))
	}
}

// The instance pass's retirable excludes forward rows (spec §4.3, the
// sidecar rule). Witnessed where the instance pass would otherwise reach
// one: a box whose region is the row's fleet, claims on (the forward phase
// is off, so the row stands), with a ClaimRetire hook that records every
// row the instance pass hands it; and a dry run, whose would-remove lines
// name every row the instance pass judges retired.
func TestInstancePassNeverRetiresForwardRows(t *testing.T) {
	s := dirStore(t)
	bah, _ := fwdSetup(t, s)
	row := forwardRowFor(fwdRecord(bah, "shop", "shop.example.com", "fleet/home"))

	t.Run("claims on", func(t *testing.T) {
		reg := regWith(t)
		if err := reg.PutForward(row); err != nil {
			t.Fatal(err)
		}
		var handed []string
		cfg := ReconcileConfig{Region: "fleet/home", DataDir: "/data", ClaimEnabled: true,
			ClaimRetire: func(_ context.Context, rt registry.Route) error {
				handed = append(handed, rt.Host)
				return nil
			}}
		mustPass(t, s, reg, cfg)
		if len(handed) != 0 {
			t.Errorf("the instance pass handed forward rows to its retirement: %v", handed)
		}
		if getRow(t, reg, row.Host) == nil {
			t.Error("the forward row is gone")
		}
	})
	t.Run("dry run", func(t *testing.T) {
		reg := regWith(t)
		if err := reg.PutForward(row); err != nil {
			t.Fatal(err)
		}
		logs := fwdLog(t)
		mustPass(t, s, reg, ReconcileConfig{Region: "fleet/home", DataDir: "/data", DryRun: true})
		out := logs.take()
		if strings.Contains(out, "would remove retired forward route") {
			t.Errorf("the instance pass judged a forward row retired:\n%s", out)
		}
		if !strings.Contains(out, "provision: dry-run: would retire forward row shop.example.com") {
			t.Errorf("the forward phase did not judge it (positive control):\n%s", out)
		}
	})
}

// The instance pass never writes over a forward row at an in-scope record's
// host: a record moved from a fleet back to this box's region, on a pass
// that is not whole, leaves the forward row as it is and mints nothing.
func TestInstancePassLeavesAForwardRowAtItsHost(t *testing.T) {
	s := dirStore(t)
	bah, _ := fwdSetup(t, s)
	rec := fwdRecord(bah, "shop", "shop.example.com", "fleet/home")
	other := fwdRecord(bah, "blog", "blog.example.com", "fleet/home")
	mustCreate(t, s, rec, other)
	reg := regWith(t)
	cfg := hubCfg(map[string]string{"home": bah})
	mustPass(t, s, reg, cfg)
	before := wantForward(t, reg, rec)
	if err := SetRecordRegion(ctx, s, bah, "shop", rec.Host, "uk"); err != nil {
		t.Fatal(err)
	}
	logs := fwdLog(t)
	mustPass(t, failGetStore{s, RecordKey(bah, "blog", other.Host)}, reg, cfg)
	if got := getRow(t, reg, rec.Host); got == nil || *got != before {
		t.Fatalf("a pass that was not whole changed the forward row: %+v", got)
	}
	if !strings.Contains(logs.take(), "provision: shop.example.com: a forward row holds the host; the forward phase retires it on a whole pass") {
		t.Error("the instance pass did not say why it left the host")
	}
	mustPass(t, s, reg, cfg)
	if rt := getRow(t, reg, rec.Host); rt == nil || rt.Kind != "instance" {
		t.Fatalf("whole pass: row = %+v, want the instance row", rt)
	}
}

// Task 7's carry: retireAbortedSeedRow never removes a forward row. Claims
// on, so a removal would go to the ClaimRetire hook rather than to
// reg.Delete (whose own refusal is the second guard).
func TestRetireAbortedSeedRowLeavesAForwardRow(t *testing.T) {
	s := dirStore(t)
	bah, _ := fwdSetup(t, s)
	rec := fwdRecord(bah, "shop", "shop.example.com", "fleet/home")
	rec.Seed = &SeedSource{ID: "seed-1", Kind: seeds.KindReplica}
	row := forwardRowFor(rec)
	reg := regWith(t)
	if err := reg.PutForward(row); err != nil {
		t.Fatal(err)
	}
	stored := *getRow(t, reg, row.Host)
	var handed []string
	cfg := ReconcileConfig{Region: "fleet/home", DataDir: "/data", ClaimEnabled: true,
		ClaimRetire: func(_ context.Context, rt registry.Route) error {
			handed = append(handed, rt.Host)
			return nil
		}}
	retireAbortedSeedRow(ctx, reg, cfg, rec, stored)
	if len(handed) != 0 {
		t.Errorf("retireAbortedSeedRow handed a forward row to its retirement: %v", handed)
	}
	if getRow(t, reg, row.Host) == nil {
		t.Error("the forward row is gone")
	}
}

// The phase writes and deletes only forward rows: an instance row, a
// sidecar row, a Platform row and a hand row are untouched while it mints
// one forward row and retires another, on a hub and on a box that is not.
func TestForwardPhaseNeverTouchesOtherRows(t *testing.T) {
	s := dirStore(t)
	bah, _ := fwdSetup(t, s)
	inst := fwdRecord(bah, "blog", "blog.example.com", "uk")
	mustCreate(t, s, inst, fwdRecord(bah, "shop", "shop.example.com", "fleet/home"))
	others := []registry.Route{
		{Host: "side.example.com", Kind: SidecarKind, App: "x", Account: bah, Region: "uk", Provisioned: true, Status: "ready"},
		{Host: "www.example.com", Kind: "static", App: "x", Account: bah, Platform: true, Status: "ready"},
		{Host: "hand.example.com", Kind: "instance", App: "x", Account: bah, Socket: "/run/carlos/hand.sock", Status: "ready"},
		{Host: "fleethand.example.com", Kind: "instance", App: "x", Account: bah, Region: "fleet/home", Socket: "/run/carlos/fh.sock", Status: "ready"},
	}
	for _, cfg := range []ReconcileConfig{hubCfg(map[string]string{"home": bah}), {Region: "uk", DataDir: "/data"}} {
		reg := regWith(t, others...)
		if err := reg.PutForward(forwardRowFor(fwdRecord(bah, "shop2", "gone.example.com", "fleet/home"))); err != nil {
			t.Fatal(err)
		}
		mustPass(t, s, reg, cfg) // mints the instance row
		before := nonForward(t, reg)
		if len(before) != len(others)+1 {
			t.Fatalf("fixture: %d non-forward rows, want %d", len(before), len(others)+1)
		}
		mustPass(t, s, reg, cfg)
		mustPass(t, s, reg, cfg)
		if after := nonForward(t, reg); !reflect.DeepEqual(before, after) {
			t.Errorf("hub %v: other rows changed:\nbefore %+v\nafter  %+v", cfg.FleetOwners != nil, before, after)
		}
		wantNoRow(t, reg, "gone.example.com", "the forward row whose record is gone")
		if cfg.FleetOwners != nil {
			wantForward(t, reg, fwdRecord(bah, "shop", "shop.example.com", "fleet/home"))
		}
	}
}

func nonForward(t *testing.T, reg *registry.Registry) []registry.Route {
	t.Helper()
	rows, err := reg.List()
	if err != nil {
		t.Fatal(err)
	}
	var out []registry.Route
	for _, rt := range rows {
		if !rt.IsForward() {
			out = append(out, rt)
		}
	}
	return out
}

// getCounter counts every read of every key.
type getCounter struct {
	*release.DirStore
	mu   sync.Mutex
	gets map[string]int
}

func (c *getCounter) count(key string) {
	c.mu.Lock()
	c.gets[key]++
	c.mu.Unlock()
}

func (c *getCounter) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.count(key)
	return c.DirStore.Get(ctx, key)
}

func (c *getCounter) GetIfChanged(ctx context.Context, key, etag string) ([]byte, string, bool, error) {
	c.count(key)
	return c.DirStore.GetIfChanged(ctx, key, etag)
}

func (c *getCounter) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	c.count(key)
	return c.DirStore.Open(ctx, key)
}

func (c *getCounter) take() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	g := c.gets
	c.gets = map[string]int{}
	return g
}

// Step 1 (R2-4) and the §6 budget: a forward app costs one trash marker GET
// per pass, and its manifest, seed, kind marker and policy are never read.
// An in-scope app beside it reads its manifest (the positive control).
func TestForwardAppsReadOnlyTheMarker(t *testing.T) {
	c := &getCounter{DirStore: dirStore(t), gets: map[string]int{}}
	bah, _ := fwdSetup(t, c)
	shop := fwdRecord(bah, "shop", "shop.example.com", "fleet/home")
	mustCreate(t, c, shop, fwdRecord(bah, "blog", "blog.example.com", "uk"))
	reg := regWith(t)
	cfg := hubCfg(map[string]string{"home": bah})
	for pass := 1; pass <= 2; pass++ {
		c.take()
		mustPass(t, c, reg, cfg)
		gets := c.take()
		wantForward(t, reg, shop)
		if n := gets[release.AppTombstoneKey(bah, "shop")]; n != 1 {
			t.Errorf("pass %d: %d trash marker reads for the forward app, want 1", pass, n)
		}
		prefix := release.AppPrefix(bah, "shop")
		for key, n := range gets {
			switch {
			case key == release.AppTombstoneKey(bah, "shop"), strings.HasPrefix(key, RecordsPrefix(bah, "shop")):
			case strings.HasPrefix(key, prefix), key == release.AppPolicyKey(bah, "shop"):
				t.Errorf("pass %d: the forward app's %s was read %d times", pass, key, n)
			}
		}
		if gets[ManifestKey(bah, "blog")] == 0 {
			t.Errorf("pass %d: the in-scope app's manifest was not read (the count is blind)", pass)
		}
	}
}

// "Given neither" covers the import journal too (Task 10 fix round 2):
// armed, an in-progress import at a colliding host whose journal would roll
// back (its record says aborted) is left alone. The swapped row stays byte
// for byte, the journal row stays for a later pass, and no rollback step
// runs. Dormant, today's rollback runs: the original row is back and the
// journal is gone.
func TestForwardCollisionLeavesAnImportJournal(t *testing.T) {
	for _, armed := range []bool{true, false} {
		t.Run(map[bool]string{true: "armed", false: "dormant"}[armed], func(t *testing.T) {
			x := journaledImport(t, seeds.StateAborted)
			bah := writeAccountManifest(t, x.s, fwdOwnerID, "Shop owner")
			mustCreate(t, x.s, fwdRecord(bah, "shop", x.rec.Host, "fleet/home"))
			if armed {
				x.cfg.FleetOwners = func() (map[string]string, error) { return map[string]string{"home": bah}, nil }
			}
			b := x.box(t)
			logs := fwdLog(t)
			if err := Reconcile(ctx, x.s, x.reg, x.cfg); err != nil {
				t.Fatal(err)
			}
			out := logs.take()
			if armed {
				x.untouched(t) // the row and the journal row, exactly
				if len(b.steps) != 0 {
					t.Fatalf("armed: a rollback step ran: %q", b.steps)
				}
				if !strings.Contains(out, "provision: "+x.rec.Host+": import "+x.rec.Seed.ID+" left alone this pass: a fleet record names this host too") {
					t.Errorf("armed: the waiting journal was not logged:\n%s", out)
				}
				return
			}
			if got := mustGet(t, x.reg, x.rec.Host); !reflect.DeepEqual(*got, x.j.Original) {
				t.Fatalf("dormant: row = %+v, want the original %+v", *got, x.j.Original)
			}
			if j, _ := x.reg.ImportJournal(x.rec.Host); j != nil {
				t.Fatalf("dormant: the journal is still there: %+v", j)
			}
		})
	}
}

// And the removal phase (Task 10 fix round 2, the same invariant): armed,
// an instance row at a colliding host is not retired even when its app is
// in the trash (marker read, production clear); dormant, it is.
func TestForwardCollisionKeepsTheRowOfATrashedApp(t *testing.T) {
	for _, armed := range []bool{true, false} {
		t.Run(map[bool]string{true: "armed", false: "dormant"}[armed], func(t *testing.T) {
			s := dirStore(t)
			bah, baj := fwdSetup(t, s)
			here := fwdRecord(baj, "blog", "clash.example.com", "uk")
			mustCreate(t, s, here)
			cfg := ReconcileConfig{Region: "uk", DataDir: "/data"}
			if armed {
				cfg = hubCfg(map[string]string{"home": bah})
			}
			reg := regWith(t)
			mustPass(t, s, reg, cfg)
			before := getRow(t, reg, here.Host)
			if before == nil {
				t.Fatal("fixture: no instance row")
			}
			mustCreate(t, s, fwdRecord(bah, "shop", here.Host, "fleet/home"))
			if err := release.TrashApp(ctx, s, baj, "blog", "owner@example.com", time.Now()); err != nil {
				t.Fatal(err)
			}
			mustPass(t, s, reg, cfg)
			got := getRow(t, reg, here.Host)
			if armed && (got == nil || *got != *before) {
				t.Errorf("armed: the row at a colliding host = %+v, want it kept as it was", got)
			}
			if !armed && got != nil {
				t.Errorf("dormant: the trashed app's row was not retired: %+v", got)
			}
		})
	}
}

// TestForwardRowCarriesTheLabel (managed fleets 1b, rule 3): a labelled
// record's forward row carries its box as FleetLabel and as FleetBox from
// the first mint, so the first request goes to the right box; a relabel
// rewrites the row on the next pass. An unlabelled record's row carries
// neither.
func TestForwardRowCarriesTheLabel(t *testing.T) {
	plain := fwdRecord("bah", "shop", "shop.example.com", "fleet/pi")
	if rt := forwardRowFor(plain); rt.FleetLabel != "" || rt.FleetBox != "" {
		t.Fatalf("unlabelled record: label %q box %q, want both empty", rt.FleetLabel, rt.FleetBox)
	}
	labelled := plain
	labelled.FleetBox = "pi-2"
	if rt := forwardRowFor(labelled); rt.FleetLabel != "pi-2" || rt.FleetBox != "pi-2" {
		t.Fatalf("labelled record: label %q box %q, want pi-2 pi-2", rt.FleetLabel, rt.FleetBox)
	}

	s := dirStore(t)
	bah, _ := fwdSetup(t, s)
	rec := fwdRecord(bah, "shop", "shop.example.com", "fleet/pi")
	rec.FleetBox, rec.FleetBoxAt = "pi-2", "2026-10-30T09:00:00Z"
	mustCreate(t, s, rec)
	reg := regWith(t)
	cfg := hubCfg(map[string]string{"pi": bah})
	mustPass(t, s, reg, cfg)
	if got := wantForward(t, reg, rec); got.FleetLabel != "pi-2" || got.FleetBox != "pi-2" {
		t.Fatalf("minted: label %q box %q, want pi-2 pi-2", got.FleetLabel, got.FleetBox)
	}

	cur, err := GetRecord(ctx, s, bah, rec.App, rec.Host)
	if err != nil {
		t.Fatal(err)
	}
	if err := SetRecordFleetBox(ctx, s, bah, rec.App, rec.Host,
		FleetBoxExpect{Region: "fleet/pi", Label: "pi-2", CreatedAt: cur.CreatedAt}, "pi-1", time.Now()); err != nil {
		t.Fatal(err)
	}
	mustPass(t, s, reg, cfg)
	if got := getRow(t, reg, rec.Host); got == nil || got.FleetLabel != "pi-1" || got.FleetBox != "pi-1" {
		t.Fatalf("after the relabel: %+v, want label and box pi-1", got)
	}
}

// TestQuietPassWritesNothingForABoundUnlabelledRow: a forward row a binding
// has bound, its record unlabelled, is current as it is: the binding is not
// the record's to undo, so the next passes write nothing. A labelled row is
// as quiet once minted. The witness is a trigger counting every insert and
// update on routes, over three passes.
func TestQuietPassWritesNothingForABoundUnlabelledRow(t *testing.T) {
	s := dirStore(t)
	bah, _ := fwdSetup(t, s)
	plain := fwdRecord(bah, "shop", "shop.example.com", "fleet/pi")
	labelled := fwdRecord(bah, "shop2", "shop2.example.com", "fleet/pi")
	labelled.FleetBox, labelled.FleetBoxAt = "pi-2", "2026-10-30T09:00:00Z"
	mustCreate(t, s, plain, labelled)

	path := filepath.Join(t.TempDir(), "registry.db")
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertFleet(registry.Fleet{Name: "pi", Account: bah, Bucket: "pi-data"}); err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"pi-1", "pi-2"} {
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: "pi", Label: label, TokenHash: strings.Repeat("a", 64), Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`CREATE TABLE t5_writes (host TEXT)`,
		`CREATE TRIGGER t5_i AFTER INSERT ON routes BEGIN INSERT INTO t5_writes VALUES (new.host); END`,
		`CREATE TRIGGER t5_u AFTER UPDATE ON routes BEGIN INSERT INTO t5_writes VALUES (new.host); END`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	writes := func() map[string]int {
		t.Helper()
		rows, err := db.Query(`SELECT host, COUNT(*) FROM t5_writes GROUP BY host`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]int{}
		for rows.Next() {
			var h string
			var n int
			if err := rows.Scan(&h, &n); err != nil {
				t.Fatal(err)
			}
			out[h] = n
		}
		if _, err := db.Exec(`DELETE FROM t5_writes`); err != nil {
			t.Fatal(err)
		}
		return out
	}

	cfg := hubCfg(map[string]string{"pi": bah})
	for pass := 1; pass <= 3; pass++ {
		mustPass(t, s, reg, cfg)
		got := writes()
		if pass == 1 {
			if got[plain.Host] != 1 || got[labelled.Host] != 1 {
				t.Fatalf("pass 1 writes %v, want one mint each", got)
			}
			// The binding the plain row's box publishes after a wake.
			if changed, err := reg.SetFleetBoxIf(plain.Host, "pi", "pi-1"); err != nil || !changed {
				t.Fatalf("SetFleetBoxIf = %v, %v; want the unlabelled row bound", changed, err)
			}
			writes()
			continue
		}
		if len(got) != 0 {
			t.Errorf("pass %d wrote %v, want nothing", pass, got)
		}
		if rt := getRow(t, reg, plain.Host); rt == nil || rt.FleetBox != "pi-1" || rt.FleetLabel != "" {
			t.Errorf("pass %d: the bound unlabelled row is %+v, want box pi-1 kept, no label", pass, rt)
		}
		if rt := getRow(t, reg, labelled.Host); rt == nil || rt.FleetBox != "pi-2" || rt.FleetLabel != "pi-2" {
			t.Errorf("pass %d: the labelled row is %+v, want box and label pi-2", pass, rt)
		}
	}
}
