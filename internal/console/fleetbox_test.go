package console

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Managed fleets 1b, Task 2: the console names a box for each new instance
// of a fleet with two or more boxes, behind the activation gate. App shop
// (and blog) in bab, fleet pi, boxes pi-1, pi-2, ..., hosts under
// example.com.

// fleetBoxWorld is shop in bab, its instances enabled, placed on fleet pi,
// with each of boxes registered active and a fresh, rootfs-ready heartbeat
// at the record label floor (release.FleetRecordLabelFloor, above the box
// label floor), so a create on two or more boxes is labelled (D1). The
// console runs that floor too.
func fleetBoxWorld(t *testing.T, code string, boxes ...string) (*consoleFixture, string, *registry.Registry) {
	t.Helper()
	fx, token := fleetFixture(t, code)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	reg := openTestReg(t, fx)
	t.Cleanup(func() { reg.Close() })
	if st, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new",
		map[string]string{"name": "pi", "bucket": "pi-fleet-data"}, token); st != http.StatusOK {
		t.Fatalf("create fleet pi = %d %v", st, body)
	}
	enableInstances(t, fx, "shop", rootfsShopManifest())
	placeShop(t, fx, token, "pi")
	for _, b := range boxes {
		registerFleetBox(t, reg, "pi", b)
		piBeat(t, fx, b, true, time.Now(), release.FleetRecordLabelFloor)
	}
	fx.srv.consoleBuild = release.FleetRecordLabelFloor
	return fx, token, reg
}

// piBeat writes box's heartbeat on fleet pi.
func piBeat(t *testing.T, fx *consoleFixture, box string, ready bool, at time.Time, rel string) {
	t.Helper()
	writeFleetBoxOn(t, fx, "pi", box, "", ready, at, rel)
}

// createShopAt creates shop's instance at host through the door, and
// returns the stored record.
func createShopAt(t *testing.T, fx *consoleFixture, token, host string) *provision.Record {
	t.Helper()
	if code, out := createShop(t, fx, token, `{"host":"`+host+`"}`); code != http.StatusCreated {
		t.Fatalf("create %s = %d %s", host, code, out)
	}
	rec, _ := storedShop(t, fx, host)
	return rec
}

// putFleetRecord writes a record of app on fleet pi straight to the bucket,
// with mut applied first.
func putFleetRecord(t *testing.T, fx *consoleFixture, app, host string, mut func(*provision.Record)) {
	t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.TrimSuffix(host, ".example.com"), App: app,
		Account: fx.sqid, Region: "fleet/pi", Channel: "edge", CreatedAt: time.Now().UTC()}
	if mut != nil {
		mut(&rec)
	}
	if err := provision.CreateRecord(context.Background(), fx.rel, rec); err != nil {
		t.Fatal(err)
	}
}

// placeBlog claims app blog in bab and places it on fleet pi in the store.
func placeBlog(t *testing.T, fx *consoleFixture) {
	t.Helper()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "blog", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SetAppPlacement(OpsAccountID, "blog", "fleet/pi"); err != nil {
		t.Fatal(err)
	}
}

func wantNoLabel(t *testing.T, rec *provision.Record) {
	t.Helper()
	if rec.FleetBox != "" || rec.FleetBoxAt != "" || rec.FleetBoxMoved {
		t.Fatalf("record %s labelled %q at %q (moved %v); want no label", rec.Host, rec.FleetBox, rec.FleetBoxAt, rec.FleetBoxMoved)
	}
}

func wantLabel(t *testing.T, rec *provision.Record, box string) {
	t.Helper()
	if rec.FleetBox != box {
		t.Fatalf("record %s labelled %q; want %q", rec.Host, rec.FleetBox, box)
	}
	at, err := time.Parse(time.RFC3339Nano, rec.FleetBoxAt)
	if err != nil || time.Since(at) > time.Minute || at.Location() != time.UTC {
		t.Fatalf("record %s assigned at %q (%v); want now, UTC", rec.Host, rec.FleetBoxAt, err)
	}
	if rec.FleetBoxMoved {
		t.Fatalf("record %s born moved", rec.Host)
	}
}

func TestCreateOnASingleBoxFleetLeavesNoLabel(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-fb-single", "pi-1")
	wantNoLabel(t, createShopAt(t, fx, token, "a.example.com"))
	v, err := fx.srv.loadFleetView(context.Background(), "pi")
	if err != nil {
		t.Fatal(err)
	}
	if v.Active || v.labelActive() {
		t.Fatalf("a one-box fleet's view %+v is active", v)
	}
}

func TestCreateLabelsTheLeastLoadedReadyBox(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-fb-least", "pi-1", "pi-2", "pi-3")
	// Two records already on pi-1 and one on pi-2, from an earlier pass.
	putFleetRecord(t, fx, "shop", "x1.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	putFleetRecord(t, fx, "shop", "x2.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	putFleetRecord(t, fx, "shop", "x3.example.com", func(r *provision.Record) { r.FleetBox = "pi-2" })
	wantLabel(t, createShopAt(t, fx, token, "a.example.com"), "pi-3")
	// pi-2 and pi-3 hold one each now: the tie goes by label.
	wantLabel(t, createShopAt(t, fx, token, "b.example.com"), "pi-2")
	wantLabel(t, createShopAt(t, fx, token, "c.example.com"), "pi-3")
	wantLabel(t, createShopAt(t, fx, token, "d.example.com"), "pi-1")
}

func TestCreateSkipsStaleDrainingAndDetachedBoxes(t *testing.T) {
	fx, token, reg := fleetBoxWorld(t, "code-fb-skip", "pi-1", "pi-2", "pi-3", "pi-4")
	piBeat(t, fx, "pi-1", true, time.Now().Add(-time.Hour), release.FleetRecordLabelFloor) // stale
	if err := reg.SetFleetBoxStatus("pi", "pi-2", "detached"); err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for i := 0; i < 4; i++ {
		rec := createShopAt(t, fx, token, fmt.Sprintf("s%d.example.com", i))
		got[rec.FleetBox]++
	}
	if got["pi-3"] != 2 || got["pi-4"] != 2 || len(got) != 2 {
		t.Fatalf("labels %v; want two each on pi-3 and pi-4, none on the stale pi-1 or the detached pi-2", got)
	}

	// A draining box is never a destination; the choice needs only one
	// eligible box, whatever the others' freshness; exclude is honoured.
	ready := fleetBoxView{Fresh: true, RootfsReady: true, AtRootfsFloor: true, AtLabelFloor: true}
	box := func(label string, mut func(*fleetBoxView)) fleetBoxView {
		b := ready
		b.Label = label
		if mut != nil {
			mut(&b)
		}
		return b
	}
	v := fleetView{Boxes: []fleetBoxView{
		box("pi-1", func(b *fleetBoxView) { b.Draining = true }),
		box("pi-2", func(b *fleetBoxView) { b.Fresh = false }),
		box("pi-3", nil),
		box("pi-4", func(b *fleetBoxView) { b.RootfsReady = false }),
	}, Load: map[string]int{"pi-3": 5}}
	for _, tc := range []struct {
		rootfs  bool
		exclude string
		want    string
	}{
		{false, "", "pi-4"},
		{true, "", "pi-3"},
		{false, "pi-4", "pi-3"},
		{true, "pi-3", ""},
	} {
		if got := v.chooseDestination(tc.rootfs, tc.exclude); got != tc.want {
			t.Errorf("chooseDestination(rootfs %v, exclude %q) = %q; want %q", tc.rootfs, tc.exclude, got, tc.want)
		}
	}
	below := fleetView{Boxes: []fleetBoxView{box("pi-1", func(b *fleetBoxView) { b.AtLabelFloor = false })}}
	if got := below.chooseDestination(false, ""); got != "" {
		t.Errorf("a box below the label floor was chosen: %q", got)
	}
}

func TestGateNeedsEveryDeploymentBoxCurrent(t *testing.T) {
	fx, token, reg := fleetBoxWorld(t, "code-fb-deploy", "pi-1", "pi-2")
	// A platform box below the floor.
	writeFleetBoxOn(t, fx, "", "box-1", "", true, time.Now(), "v0.32.9")
	wantCreateUnavailable(t, fx, token, "a.example.com")
	writeFleetBoxOn(t, fx, "", "box-1", "", true, time.Now(), release.FleetBoxLabelFloor)

	// A box of another fleet below the floor.
	if st, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new",
		map[string]string{"name": "away", "bucket": "away-fleet-data"}, token); st != http.StatusOK {
		t.Fatalf("create fleet away = %d %v", st, body)
	}
	registerFleetBox(t, reg, "away", "aw-1")
	writeFleetBoxOn(t, fx, "away", "aw-1", "", true, time.Now(), "v0.31.1")
	wantCreateUnavailable(t, fx, token, "b.example.com")
	writeFleetBoxOn(t, fx, "away", "aw-1", "", true, time.Now(), release.FleetBoxLabelFloor)

	// A box of this fleet that names no release.
	piBeat(t, fx, "pi-2", true, time.Now(), "")
	wantCreateUnavailable(t, fx, token, "c.example.com")
	piBeat(t, fx, "pi-2", true, time.Now(), release.FleetRecordLabelFloor)

	// The console itself below the floor: a release before it. A build
	// that is not a release (#1060) answers SR-6-C06 instead, covered by
	// TestCreateRefusesBelowLabelFloor.
	fx.srv.consoleBuild = release.StatelessReplicasFloor
	wantCreateUnavailable(t, fx, token, "d.example.com")
	fx.srv.consoleBuild = release.FleetRecordLabelFloor

	// Every box and the console current: labelled.
	wantLabel(t, createShopAt(t, fx, token, "e.example.com"), "pi-1")
}

func TestGateClosedForAFleetWithSidecars(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-fb-sidecars", "pi-1", "pi-2")
	wantLabel(t, createShopAt(t, fx, token, "z.example.com"), "pi-1") // open before the sidecar
	if err := provision.CreateSidecarRecord(context.Background(), fx.rel, provision.SidecarRecord{Schema: 1, Name: "bot",
		Host: provision.SidecarHost("bot", "shop", fx.sqid), App: "shop", Account: fx.sqid, Region: "fleet/pi",
		Channel: "edge", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	wantCreateUnavailable(t, fx, token, "a.example.com")
	v, err := fx.srv.loadFleetView(context.Background(), "pi")
	if err != nil {
		t.Fatal(err)
	}
	if !v.HasSidecars || v.labelActive() {
		t.Fatalf("view %+v; want sidecars seen and the gate closed", v)
	}
}

func TestGateClosedForAnUnmanagedRecord(t *testing.T) {
	off := false
	for _, tc := range []struct {
		name string
		mut  func(*provision.Record)
	}{
		{"an addr record", func(r *provision.Record) { r.Kind = "instance"; r.Addr = "127.0.0.1:9000" }},
		{"an addrs record", func(r *provision.Record) { r.Kind = "instance"; r.Addrs = []string{"127.0.0.1:9000"} }},
		{"a binary that never hibernates", func(r *provision.Record) { r.Hibernate = &off }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx, token, _ := fleetBoxWorld(t, "code-fb-unmanaged", "pi-1", "pi-2")
			wantLabel(t, createShopAt(t, fx, token, "z.example.com"), "pi-1") // open before it
			putFleetRecord(t, fx, "shop", "svc.example.com", tc.mut)
			// It closes the host-claim gate; D1 labels new creates beside it.
			v, err := fx.srv.loadFleetView(context.Background(), "pi")
			if err != nil || !v.Unmovable || v.labelActive() {
				t.Fatalf("view %+v, %v; want it unmovable and the host-claim gate closed", v, err)
			}
			wantLabel(t, createShopAt(t, fx, token, "a.example.com"), "pi-2")
			wantLabel(t, createShopAt(t, fx, token, "b.example.com"), "pi-1")
		})
	}

	on := true
	for _, tc := range []struct {
		name string
		rec  provision.Record
		want bool
	}{
		{"a binary instance", provision.Record{}, true},
		{"a binary that hibernates", provision.Record{Hibernate: &on}, true},
		{"a binary that never hibernates", provision.Record{Hibernate: &off}, false},
		{"an always-on rootfs instance", provision.Record{Runtime: provision.RuntimeRootfsV1, Hibernate: &off}, true},
		{"an addr record", provision.Record{Addr: "127.0.0.1:9000"}, false},
		{"an addrs record", provision.Record{Addrs: []string{"127.0.0.1:9000"}}, false},
	} {
		if got := movable(tc.rec); got != tc.want {
			t.Errorf("movable(%s) = %v; want %v", tc.name, got, tc.want)
		}
	}
}

func TestGateClosedOnAnIncompleteListing(t *testing.T) {
	t.Run("a skipped heartbeat below the floor", func(t *testing.T) {
		fx, token, _ := fleetBoxWorld(t, "code-fb-skipped", "pi-1", "pi-2")
		writeFleetBoxOn(t, fx, "", "box-old", "", true, time.Now(), "v0.30.0")
		base := fx.srv.cfg.Releases
		fx.srv.cfg.Releases = &failGetStore{Store: base, key: "status/boxes/box-old.json"}
		boxes, complete, err := fx.srv.loadDeploymentBoxesComplete(context.Background())
		if err != nil || complete {
			t.Fatalf("loadDeploymentBoxesComplete = %d boxes, complete %v, %v; want incomplete", len(boxes), complete, err)
		}
		wantCreateUnavailable(t, fx, token, "a.example.com")
		fx.srv.cfg.Releases = base
	})
	t.Run("a capped listing", func(t *testing.T) {
		fx, token, _ := fleetBoxWorld(t, "code-fb-capped", "pi-1", "pi-2")
		for i := 0; i <= 200; i++ {
			writeFleetBoxOn(t, fx, "", fmt.Sprintf("box-%03d", i), "", true, time.Now(), release.FleetBoxLabelFloor)
		}
		if _, complete, err := fx.srv.loadDeploymentBoxesComplete(context.Background()); err != nil || complete {
			t.Fatalf("a capped listing: complete %v, %v; want incomplete", complete, err)
		}
		wantCreateUnavailable(t, fx, token, "a.example.com")
	})
	t.Run("everything read", func(t *testing.T) {
		fx, _, _ := fleetBoxWorld(t, "code-fb-complete", "pi-1", "pi-2")
		writeFleetBoxOn(t, fx, "", "box-1", "", true, time.Now(), release.FleetBoxLabelFloor)
		boxes, complete, err := fx.srv.loadDeploymentBoxesComplete(context.Background())
		if err != nil || !complete || len(boxes) != 3 {
			t.Fatalf("loadDeploymentBoxesComplete = %d boxes, complete %v, %v; want the platform box and pi's two", len(boxes), complete, err)
		}
	})
}

func TestSidecarOnlyAppClosesTheGate(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-fb-sidecar-only", "pi-1", "pi-2")
	placeBlog(t, fx)
	wantLabel(t, createShopAt(t, fx, token, "z.example.com"), "pi-1") // open before blog's sidecar
	if err := provision.CreateSidecarRecord(context.Background(), fx.rel, provision.SidecarRecord{Schema: 1, Name: "bot",
		Host: provision.SidecarHost("bot", "blog", fx.sqid), App: "blog", Account: fx.sqid, Region: "fleet/pi",
		Channel: "edge", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	_, sidecars, complete, err := fx.srv.fleetInventoryFor(context.Background(), "pi")
	if err != nil || !complete || sidecars != 1 {
		t.Fatalf("inventory: %d sidecars, complete %v, %v; want blog's one", sidecars, complete, err)
	}
	wantCreateUnavailable(t, fx, token, "a.example.com")
}

// countStore counts store calls by kind and key, and forwards the listing
// with ETags the inventory asks for.
type countStore struct {
	release.Store
	mu    sync.Mutex
	gets  map[string]int
	puts  map[string]int
	lists map[string]int
}

func newCountStore(inner release.Store) *countStore {
	return &countStore{Store: inner, gets: map[string]int{}, puts: map[string]int{}, lists: map[string]int{}}
}

func (c *countStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.mu.Lock()
	c.gets[key]++
	c.mu.Unlock()
	return c.Store.Get(ctx, key)
}

func (c *countStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	c.mu.Lock()
	c.puts[key]++
	c.mu.Unlock()
	return c.Store.Put(ctx, key, body, ifMatch)
}

func (c *countStore) List(ctx context.Context, prefix string) ([]string, error) {
	c.mu.Lock()
	c.lists[prefix]++
	c.mu.Unlock()
	return c.Store.List(ctx, prefix)
}

func (c *countStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	c.mu.Lock()
	c.lists[prefix]++
	c.mu.Unlock()
	inner := c.Store
	if d, ok := inner.(*deletableStore); ok {
		inner = d.Store // the fixture's wrapper lists no ETags; its DirStore does
	}
	return inner.(release.ETagLister).ListETags(ctx, prefix)
}

func (c *countStore) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gets, c.puts, c.lists = map[string]int{}, map[string]int{}, map[string]int{}
}

// recordGets is how many reads of app's instance records were made.
func (c *countStore) recordGets(sqid, app string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for k, v := range c.gets {
		if provision.IsInstanceRecordKeyOf(k, sqid, app) {
			n += v
		}
	}
	return n
}

// recordPuts is how many writes of any instance record were made.
func (c *countStore) recordPuts() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for k, v := range c.puts {
		if strings.Contains(k, "/instances/") && strings.HasSuffix(k, ".json") {
			n += v
		}
	}
	return n
}

// getsOf is how many reads of keys were made.
func (c *countStore) getsOf(keys ...string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, k := range keys {
		n += c.gets[k]
	}
	return n
}

// listsOf is how many listings of prefixes were made.
func (c *countStore) listsOf(prefixes ...string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, p := range prefixes {
		n += c.lists[p]
	}
	return n
}

func TestInventoryRereadsOnlyChangedRecords(t *testing.T) {
	fx, _, _ := fleetBoxWorld(t, "code-fb-reread", "pi-1", "pi-2")
	for _, h := range []string{"a", "b", "c"} {
		putFleetRecord(t, fx, "shop", h+".example.com", nil)
	}
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs
	ctx := context.Background()
	load := func(want int) {
		t.Helper()
		recs, _, complete, err := fx.srv.fleetInventoryFor(ctx, "pi")
		if err != nil || !complete || len(recs) != want {
			t.Fatalf("inventory: %d records, complete %v, %v; want %d", len(recs), complete, err, want)
		}
	}
	load(3)
	if n := cs.recordGets(fx.sqid, "shop"); n != 3 {
		t.Fatalf("the first load read %d records; want 3", n)
	}
	cs.reset()
	load(3)
	if n := cs.recordGets(fx.sqid, "shop"); n != 0 {
		t.Fatalf("an unchanged second load read %d records; want none", n)
	}
	if n := cs.listsOf(provision.RecordsPrefix(fx.sqid, "shop")); n != 1 {
		t.Fatalf("the second load listed shop's instances %d times; want once", n)
	}
	// One record changes: only it is read again.
	rec, err := provision.GetRecord(ctx, fx.rel, fx.sqid, "shop", "b.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := provision.SetRecordFleetBox(ctx, fx.rel, fx.sqid, "shop", "b.example.com",
		provision.FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "pi-2", time.Now()); err != nil {
		t.Fatal(err)
	}
	cs.reset()
	load(3)
	if n := cs.recordGets(fx.sqid, "shop"); n != 1 {
		t.Fatalf("one changed record cost %d reads; want 1", n)
	}
	recs, _, _, _ := fx.srv.fleetInventoryFor(ctx, "pi")
	for _, r := range recs {
		if r.Host == "b.example.com" && r.FleetBox != "pi-2" {
			t.Fatalf("the inventory kept b's old body: %+v", r)
		}
	}
	// A record that is gone leaves the inventory.
	if err := provision.DeleteRecord(ctx, fx.rel, fx.sqid, "shop", "c.example.com"); err != nil {
		t.Fatal(err)
	}
	load(2)
	// An unreadable record makes it incomplete. (failGetStore lists with no
	// ETags, so every record is read again.)
	fx.srv.cfg.Releases = &failGetStore{Store: fx.rel, key: provision.RecordKey(fx.sqid, "shop", "a.example.com")}
	if _, _, complete, err := fx.srv.fleetInventoryFor(ctx, "pi"); err != nil || complete {
		t.Fatalf("an unreadable record: complete %v, %v; want incomplete", complete, err)
	}
}

func TestConcurrentCreatesSpreadAcrossBoxes(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-fb-concurrent", "pi-1", "pi-2")
	const n = 6
	var wg sync.WaitGroup
	codes := make([]int, n)
	outs := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i], _, outs[i] = rawReq(t, http.MethodPost, instancesURL(fx, fx.sqid, "shop"), token,
				fmt.Sprintf(`{"host":"c%d.example.com"}`, i))
		}(i)
	}
	wg.Wait()
	got := map[string]int{}
	for i := 0; i < n; i++ {
		if codes[i] != http.StatusCreated {
			t.Fatalf("create %d = %d %s", i, codes[i], outs[i])
		}
		rec, _ := storedShop(t, fx, fmt.Sprintf("c%d.example.com", i))
		got[rec.FleetBox]++
	}
	if got["pi-1"] != n/2 || got["pi-2"] != n/2 {
		t.Fatalf("labels %v; want %d on each box", got, n/2)
	}
}

func TestSidecarCreateRefusedOnAMultiBoxFleet(t *testing.T) {
	sidecarShop := provision.SidecarManifest{Schema: 1, App: "shop", Channel: "edge", Args: []string{"sidecar", "run"}}
	t.Run("two boxes", func(t *testing.T) {
		fx, token, _ := fleetBoxWorld(t, "code-fb-side-multi", "pi-1", "pi-2")
		enableSidecars(t, fx, "shop", sidecarShop)
		code, _, out := rawReq(t, http.MethodPost, sidecarsURL(fx, fx.sqid, "shop"), token, `{"name":"bot"}`)
		if code != http.StatusConflict || errorText(out) != msgSidecarNeedsSingleBoxFleet("pi") {
			t.Fatalf("sidecar create = %d %s; want 409 %q", code, out, msgSidecarNeedsSingleBoxFleet("pi"))
		}
		if _, err := provision.GetSidecarRecord(context.Background(), fx.rel, fx.sqid, "shop", "bot"); err == nil {
			t.Fatal("a refused sidecar create wrote its record")
		}
	})
	t.Run("one box", func(t *testing.T) {
		fx, token, _ := fleetBoxWorld(t, "code-fb-side-single", "pi-1")
		enableSidecars(t, fx, "shop", sidecarShop)
		if code, _, out := rawReq(t, http.MethodPost, sidecarsURL(fx, fx.sqid, "shop"), token, `{"name":"bot"}`); code != http.StatusCreated {
			t.Fatalf("sidecar create on a one-box fleet = %d %s; want 201", code, out)
		}
	})
}

func TestRootfsAdmissionFollowsTheChosenBox(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-fb-rootfs", "pi-1", "pi-2")
	piBeat(t, fx, "pi-1", false, time.Now(), release.FleetRecordLabelFloor) // not rootfs-ready
	shipShop(t, fx, false)
	rec := createShopAt(t, fx, token, "a.example.com")
	if rec.Runtime != provision.RuntimeRootfsV1 {
		t.Fatalf("stored %+v; want a rootfs record", rec)
	}
	// pi-1 holds nothing and wins a tie by label, but only pi-2 is ready.
	wantLabel(t, rec, "pi-2")
	// A binary record could go to pi-1; a rootfs one still goes to pi-2.
	wantLabel(t, createShopAt(t, fx, token, "b.example.com"), "pi-2")

	// No ready destination on an active fleet: today's refusal.
	piBeat(t, fx, "pi-2", false, time.Now(), release.FleetRecordLabelFloor)
	code, out := createShop(t, fx, token, `{"host":"c.example.com"}`)
	if code != http.StatusConflict || errorText(out) != fmt.Sprintf(rootfsFleetNotReadyMsg, "pi") {
		t.Fatalf("create with no ready box = %d %s; want 409 %q", code, out, fmt.Sprintf(rootfsFleetNotReadyMsg, "pi"))
	}
	noShopRecord(t, fx, "c.example.com")
}

func TestCreateOnALabelledFleetCostsOneInventory(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-fb-cost", "pi-1", "pi-2")
	placeBlog(t, fx)
	putFleetRecord(t, fx, "blog", "blog1.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	putFleetRecord(t, fx, "blog", "blog2.example.com", func(r *provision.Record) { r.FleetBox = "pi-2" })
	// The create's other checks read blog's key for the new host (hostHolder);
	// the inventory reads only blog's records.
	blogRecs := []string{provision.RecordKey(fx.sqid, "blog", "blog1.example.com"), provision.RecordKey(fx.sqid, "blog", "blog2.example.com")}
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs

	wantLabel(t, createShopAt(t, fx, token, "a.example.com"), "pi-1")
	if n := cs.getsOf(blogRecs...); n != 2 {
		t.Fatalf("a cold create read blog's records %d times; want once each", n)
	}
	cs.reset()
	wantLabel(t, createShopAt(t, fx, token, "b.example.com"), "pi-2")
	blogInstances := provision.RecordsPrefix(fx.sqid, "blog")
	blogSidecars := provision.SidecarsPrefix(fx.sqid, "blog")
	if l, s, g := cs.listsOf(blogInstances), cs.listsOf(blogSidecars), cs.getsOf(blogRecs...); l != 1 || s != 1 || g != 0 {
		t.Fatalf("a warm create cost blog %d instance lists, %d sidecar lists and %d record reads; want 1, 1, 0", l, s, g)
	}
	if n := cs.recordPuts(); n != 1 {
		t.Fatalf("a create wrote %d instance records; want only its own", n)
	}
}

// The view's own facts, read from the fleet's heartbeats and the registry.
func TestFleetViewReadsBoxes(t *testing.T) {
	fx, _, _ := fleetBoxWorld(t, "code-fb-view", "pi-1", "pi-2")
	at := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	writeFleetBoxOn(t, fx, "pi", "pi-2", "", false, at, "v0.32.0")
	putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs
	v, err := fx.srv.loadFleetView(context.Background(), "pi")
	if err != nil {
		t.Fatal(err)
	}
	// With no request memo, each heartbeat is still read once, though the
	// fleet's and the deployment's listings both hold it.
	if n := cs.getsOf("fleets/pi/status/boxes/pi-1.json"); n != 1 {
		t.Fatalf("pi-1's heartbeat was read %d times; want once", n)
	}
	if !v.Active || v.DeploymentCurrent || v.labelActive() || v.Load["pi-1"] != 1 {
		t.Fatalf("view %+v; want active, a box below the floor, closed, one record on pi-1", v)
	}
	if len(v.Boxes) != 2 || v.Boxes[1].Label != "pi-2" || v.Boxes[1].AtLabelFloor || v.Boxes[1].RootfsReady ||
		!v.Boxes[1].AtRootfsFloor || !v.Boxes[1].Fresh || !v.Boxes[1].LastSeen.Equal(at) {
		t.Fatalf("boxes %+v", v.Boxes)
	}
}

// Review fix round 1, finding 1: a registered active box that has no
// heartbeat has no version the gate can read, so the gate stays closed.
func TestGateNeedsAHeartbeatFromEveryActiveBox(t *testing.T) {
	fx, token, reg := fleetBoxWorld(t, "code-fb-no-beat", "pi-1", "pi-2")
	wantLabel(t, createShopAt(t, fx, token, "z.example.com"), "pi-1") // open with both reporting
	registerFleetBox(t, reg, "pi", "pi-3")                            // attached, never reported
	wantCreateUnavailable(t, fx, token, "a.example.com")
	v, err := fx.srv.loadFleetView(context.Background(), "pi")
	if err != nil {
		t.Fatal(err)
	}
	if v.DeploymentCurrent || v.labelActive() {
		t.Fatalf("view %+v; want the gate closed while pi-3 has no heartbeat", v)
	}
	piBeat(t, fx, "pi-3", true, time.Now(), release.FleetRecordLabelFloor)
	wantLabel(t, createShopAt(t, fx, token, "b.example.com"), "pi-2")
}

// failETagStore fails every listing with ETags under prefix; the plain
// listing still answers.
type failETagStore struct {
	release.Store
	prefix string
}

func (f failETagStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	if strings.HasPrefix(prefix, f.prefix) {
		return nil, fmt.Errorf("injected listing failure")
	}
	inner := f.Store
	if d, ok := inner.(*deletableStore); ok {
		inner = d.Store
	}
	return inner.(release.ETagLister).ListETags(ctx, prefix)
}

// Review fix round 1, finding 2: a failed listing with ETags is a failed
// listing. The inventory does not fall back to a plain listing that
// succeeds, and the gate stays closed.
func TestInventoryListFailureClosesTheGate(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-fb-list-fail", "pi-1", "pi-2")
	putFleetRecord(t, fx, "shop", "x.example.com", nil)
	base := fx.srv.cfg.Releases
	fx.srv.cfg.Releases = failETagStore{Store: base, prefix: "nothing/"}
	wantLabel(t, createShopAt(t, fx, token, "z.example.com"), "pi-1") // open through the wrapper
	fx.srv.cfg.Releases = failETagStore{Store: base, prefix: provision.RecordsPrefix(fx.sqid, "shop")}
	if _, _, complete, err := fx.srv.fleetInventoryFor(context.Background(), "pi"); err != nil || complete {
		t.Fatalf("inventory with a failed listing: complete %v, %v; want incomplete", complete, err)
	}
	wantCreateUnavailable(t, fx, token, "a.example.com")
	fx.srv.cfg.Releases = failETagStore{Store: base, prefix: provision.SidecarsPrefix(fx.sqid, "shop")}
	wantCreateUnavailable(t, fx, token, "b.example.com")
}

// Review fix round 1, finding 3 (controller ruling): a static record is
// never labelled and does not close the gate, and it holds no load.
func TestStaticRecordsAreNeitherLabelledNorCounted(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-fb-static", "pi-1", "pi-2")
	putFleetRecord(t, fx, "shop", "site.example.com", func(r *provision.Record) { r.Kind = "static" })
	if code, out := createShop(t, fx, token, `{"host":"www.example.com","kind":"static"}`); code != http.StatusCreated {
		t.Fatalf("static create = %d %s", code, out)
	}
	rec, _ := storedShop(t, fx, "www.example.com")
	wantNoLabel(t, rec)
	v, err := fx.srv.loadFleetView(context.Background(), "pi")
	if err != nil {
		t.Fatal(err)
	}
	if !v.labelActive() || v.Unmovable || len(v.Load) != 0 {
		t.Fatalf("view %+v; want the gate open, nothing unmovable and no load from static records", v)
	}
	wantLabel(t, createShopAt(t, fx, token, "a.example.com"), "pi-1")
	wantLabel(t, createShopAt(t, fx, token, "b.example.com"), "pi-2")
	for _, tc := range []struct {
		rec  provision.Record
		want bool
	}{
		{provision.Record{Kind: "static"}, false},
		{provision.Record{}, true},
		{provision.Record{Kind: "instance"}, true},
		{provision.Record{Runtime: provision.RuntimeRootfsV1}, true},
	} {
		if got := fleetLabelsRecord(tc.rec); got != tc.want {
			t.Errorf("fleetLabelsRecord(kind %q, runtime %q) = %v; want %v", tc.rec.Kind, tc.rec.Runtime, got, tc.want)
		}
	}
}

// slotGets is how many incarnation-slot reads were made.
func (c *countStore) slotGets() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for k, v := range c.gets {
		if strings.HasPrefix(k, "control/host-incarnations/") {
			n += v
		}
	}
	return n
}

// Review fix round 1, finding 4: with lifetimes on, a warm load reads no
// record body but judges every record again, one slot read each; the
// verdict follows a slot that changed under an unchanged record; and a slot
// that cannot be read makes the inventory incomplete and closes the gate.
func TestInventoryJudgesEveryRecordEachLoad(t *testing.T) {
	fx, _, _ := fleetBoxWorld(t, "code-fb-lifetimes", "pi-1", "pi-2")
	hosts := []string{"a.example.com", "b.example.com", "c.example.com"}
	for _, h := range hosts {
		putFleetRecord(t, fx, "shop", h, func(r *provision.Record) { r.Incarnation = 1 })
		writeSlot(t, fx.rel, h, provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: fx.sqid, App: "shop"})
	}
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs
	ctx := provision.WithLifetimes(context.Background(), provision.NewLifetimeJudge())
	load := func(want int) {
		t.Helper()
		recs, _, complete, err := fx.srv.fleetInventoryFor(ctx, "pi")
		if err != nil || !complete || len(recs) != want {
			t.Fatalf("inventory: %d records, complete %v, %v; want %d", len(recs), complete, err, want)
		}
	}
	load(3) // cold
	cs.reset()
	load(3) // warm
	if r, s := cs.recordGets(fx.sqid, "shop"), cs.slotGets(); r != 0 || s != 3 {
		t.Fatalf("a warm judged load read %d records and %d slots; want 0 and one slot per record", r, s)
	}
	v, err := fx.srv.loadFleetView(ctx, "pi")
	if err != nil || !v.labelActive() {
		t.Fatalf("view %+v, %v; want the gate open", v, err)
	}

	// b's slot moves on to a later lifetime; its record's ETag does not.
	writeSlot(t, fx.rel, "b.example.com", provision.HostIncarnation{Incarnation: 2, State: provision.SlotLive, Account: fx.sqid, App: "shop"})
	recs, _, complete, err := fx.srv.fleetInventoryFor(ctx, "pi")
	if err != nil || !complete || len(recs) != 2 {
		t.Fatalf("after b's slot moved: %d records, complete %v, %v; want a and c", len(recs), complete, err)
	}
	for _, r := range recs {
		if r.Host == "b.example.com" {
			t.Fatal("the inventory kept b, whose slot no longer vouches for it")
		}
	}

	// a's slot cannot be read.
	fx.srv.cfg.Releases = &failGetStore{Store: cs, key: provision.HostIncarnationKey("a.example.com")}
	if _, _, complete, err := fx.srv.fleetInventoryFor(ctx, "pi"); err != nil || complete {
		t.Fatalf("an unreadable slot: complete %v, %v; want incomplete", complete, err)
	}
	if v, err := fx.srv.loadFleetView(ctx, "pi"); err != nil || v.Active || v.labelActive() {
		t.Fatalf("view %+v, %v; want the gate closed on an unreadable slot", v, err)
	}
}
