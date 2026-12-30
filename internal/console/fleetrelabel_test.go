package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/host"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
	"github.com/carlosframework/platform/internal/status"
)

// Managed fleets 1b, Task 6: the relabel worker (moves off lost and
// draining boxes, the pause below the floor; since D2 of the fleet record
// labels spec it writes no first label),
// the drain, and the removal rule both detach doors ask (a box that has
// run instances is detached only with its machine's termination
// confirmed). App shop
// (and blog) in bab, fleet pi, boxes pi-1, pi-2, pi-3, hosts under
// example.com.

// bindTo publishes the binding a box writes when it wins host's lease
// (internal/host, the production writer).
func bindTo(t *testing.T, fx *consoleFixture, h, box string, at time.Time) {
	t.Helper()
	if err := host.WriteFleetBinding(context.Background(), fx.rel,
		host.FleetBinding{Host: h, Fleet: "pi", Box: box, BoundAt: at.UnixMilli()}, true); err != nil {
		t.Fatal(err)
	}
}

// labelOn names box on shop's unlabelled record of h as the console's
// labelling writes do (writeRelabels' order): the box is marked labelled in
// the registry, then the record's label is written. The relabel worker no
// longer writes a first label (D2), so a test that needs a labelled record
// labels it here.
func labelOn(t *testing.T, fx *consoleFixture, reg *registry.Registry, h, box string) {
	t.Helper()
	rec := shopRec(t, fx, h)
	if err := reg.MarkFleetBoxLabelled("pi", box, time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	want := provision.FleetBoxExpect{Region: rec.Region, Label: rec.FleetBox, CreatedAt: rec.CreatedAt}
	if err := provision.SetRecordFleetBox(context.Background(), fx.rel, fx.sqid, "shop", h, want, box, time.Now()); err != nil {
		t.Fatal(err)
	}
}

// shopRec reads shop's record of h.
func shopRec(t *testing.T, fx *consoleFixture, h string) *provision.Record {
	t.Helper()
	rec, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "shop", h)
	if err != nil {
		t.Fatalf("read %s: %v", h, err)
	}
	return rec
}

// relabelPass runs one worker pass.
func relabelPass(t *testing.T, fx *consoleFixture) {
	t.Helper()
	if err := fx.srv.fleetRelabelPass(context.Background(), time.Now()); err != nil {
		t.Fatalf("relabel pass: %v", err)
	}
}

// boxRow is pi's registry row for label.
func boxRow(t *testing.T, reg *registry.Registry, label string) registry.FleetBox {
	t.Helper()
	boxes, err := reg.ListFleetBoxes("pi")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range boxes {
		if b.Label == label {
			return b
		}
	}
	t.Fatalf("no box pi/%s", label)
	return registry.FleetBox{}
}

// beat writes box's heartbeat on pi at the label floor, generated at, with
// mut applied.
func beat(t *testing.T, fx *consoleFixture, box string, at time.Time, mut func(*status.Box)) {
	t.Helper()
	b := status.Box{GeneratedAt: at, Label: box,
		Metrics: &status.BoxMetrics{Layout: &status.LayoutReport{Mode: "nested"}, RootfsReady: true, Release: release.FleetBoxLabelFloor}}
	if mut != nil {
		mut(&b)
	}
	if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/pi/"), b); err != nil {
		t.Fatal(err)
	}
}

// TestFirstLabellingIsOff pins D2 (fleet record labels spec §6): the
// worker never writes a first label. The fleet is gated open and each
// record has a binding a box wrote for it after it was created, which is
// what the removed first labelling followed; the records stay unlabelled
// across three passes at explicit times, and no box is marked labelled.
// Each binding is valid by construction: the record is created at base,
// and its binding is bound a second after the persisted creation time, so
// the test can pass only because the first labelling is off.
func TestFirstLabellingIsOff(t *testing.T) {
	fx, _, reg := fleetBoxWorld(t, "code-rl-first-off", "pi-1", "pi-2")
	base := time.Now().UTC()
	hosts := map[string]string{"a.example.com": "pi-1", "b.example.com": "pi-1", "c.example.com": "pi-2"}
	for h, box := range hosts {
		putFleetRecord(t, fx, "shop", h, func(r *provision.Record) { r.CreatedAt = base })
		created := shopRec(t, fx, h).CreatedAt
		if !created.Equal(base) {
			t.Fatalf("%s persisted created at %v; want %v", h, created, base)
		}
		bindTo(t, fx, h, box, created.Add(time.Second))
	}
	v, err := fx.srv.loadFleetViewAt(context.Background(), "pi", base)
	if err != nil {
		t.Fatal(err)
	}
	if !v.labelActive() {
		t.Fatalf("the fleet is not gated open, so the witness proves nothing: %+v", v)
	}
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs
	for i := 1; i <= 3; i++ {
		if err := fx.srv.fleetRelabelPass(context.Background(), base.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
		for h := range hosts {
			wantNoLabel(t, shopRec(t, fx, h))
		}
	}
	if n := cs.recordPuts(); n != 0 {
		t.Fatalf("three passes wrote %d records", n)
	}
	for _, l := range []string{"pi-1", "pi-2"} {
		if b := boxRow(t, reg, l); b.LabelledAt != 0 {
			t.Fatalf("%s was marked labelled with no record named on it", l)
		}
	}
}

func TestRelabelPassLeavesAnUngatedFleetAlone(t *testing.T) {
	fx, _, _ := fleetBoxWorld(t, "code-rl-ungated", "pi-1", "pi-2")
	fx.srv.consoleBuild = "v0.32.0" // the console below the floor: gate d
	putFleetRecord(t, fx, "shop", "a.example.com", nil)
	bindTo(t, fx, "a.example.com", "pi-1", time.Now())
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs
	relabelPass(t, fx)
	wantNoLabel(t, shopRec(t, fx, "a.example.com"))
	if n := cs.recordPuts(); n != 0 {
		t.Fatalf("an ungated pass wrote %d records", n)
	}
	if n := cs.getsOf("fleets/pi/bindings/a.example.com.json"); n != 0 {
		t.Fatalf("an ungated pass read %d bindings", n)
	}
}

func TestLostBoxMovesToTheSurvivor(t *testing.T) {
	fx, _, reg := fleetBoxWorld(t, "code-rl-lost", "pi-1", "pi-2")
	putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	putFleetRecord(t, fx, "shop", "b.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	putFleetRecord(t, fx, "shop", "c.example.com", func(r *provision.Record) { r.FleetBox = "pi-2" })
	piBeat(t, fx, "pi-1", true, time.Now().Add(-19*time.Minute), release.FleetBoxLabelFloor)
	relabelPass(t, fx)
	for _, h := range []string{"a.example.com", "b.example.com"} {
		if r := shopRec(t, fx, h); r.FleetBox != "pi-1" || r.FleetBoxMoved {
			t.Fatalf("silent 19 minutes: %s moved to %q", h, r.FleetBox)
		}
	}
	piBeat(t, fx, "pi-1", true, time.Now().Add(-21*time.Minute), release.FleetBoxLabelFloor)
	var logs bytes.Buffer
	restore := captureLogTo(&logs)
	relabelPass(t, fx)
	restore()
	for _, h := range []string{"a.example.com", "b.example.com", "c.example.com"} {
		if r := shopRec(t, fx, h); r.FleetBox != "pi-2" {
			t.Fatalf("silent 21 minutes: %s is on %q; want pi-2", h, r.FleetBox)
		}
	}
	if r := shopRec(t, fx, "a.example.com"); !r.FleetBoxMoved {
		t.Fatal("a move did not set FleetBoxMoved")
	}
	if !strings.Contains(logs.String(), "a.example.com") || !strings.Contains(logs.String(), "from pi-1 to pi-2") {
		t.Fatalf("no move line in the log:\n%s", logs.String())
	}
	// The silent box keeps its fleet access: it is still active.
	if b := boxRow(t, reg, "pi-1"); b.Status != "active" {
		t.Fatalf("the lost box was detached by the pass: %+v", b)
	}

	// A record on a box that is detached moves too.
	registerFleetBox(t, reg, "pi", "pi-3")
	piBeat(t, fx, "pi-3", true, time.Now(), release.FleetBoxLabelFloor)
	putFleetRecord(t, fx, "shop", "d.example.com", func(r *provision.Record) { r.FleetBox = "pi-9" })
	relabelPass(t, fx)
	if r := shopRec(t, fx, "d.example.com"); r.FleetBox != "pi-3" {
		t.Fatalf("a record on an unknown box is on %q; want the least loaded pi-3", r.FleetBox)
	}
}

// A move off a lost box that the pass planned loses to a placement change
// made after the pass read the record.
func TestRelabelLosesToAPlacementChange(t *testing.T) {
	fx, _, _ := fleetBoxWorld(t, "code-rl-race", "pi-1", "pi-2")
	putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	piBeat(t, fx, "pi-1", true, time.Now().Add(-21*time.Minute), release.FleetBoxLabelFloor) // lost
	ctx := context.Background()
	v, err := fx.srv.loadFleetView(ctx, "pi")
	if err != nil || !v.Active || v.boxGone("pi-1", time.Now()) == "" {
		t.Fatalf("view %+v, %v; want pi-1 lost on an active fleet", v, err)
	}
	// The app moves to another fleet after the pass read the record.
	if err := provision.SetRecordRegion(ctx, fx.rel, fx.sqid, "shop", "a.example.com", "fleet/other"); err != nil {
		t.Fatal(err)
	}
	moved, err := fx.srv.relabelFleet(ctx, "pi", v, time.Now())
	if err != nil || moved != 0 {
		t.Fatalf("relabelFleet = %d, %v; want nothing moved and no error", moved, err)
	}
	r := shopRec(t, fx, "a.example.com")
	wantNoLabel(t, r) // the region change cleared pi-1; the move did not land
	if r.Region != "fleet/other" {
		t.Fatalf("region %q; want the new fleet kept", r.Region)
	}
}

// Ruling 4: a record whose import has not committed keeps its box until a
// later pass.
func TestRelabelSkipsAnImportInFlight(t *testing.T) {
	fx, _, _ := fleetBoxWorld(t, "code-rl-import", "pi-1", "pi-2")
	putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) {
		r.FleetBox = "pi-1"
		r.Seed = &provision.SeedSource{ID: newSeedID(t), Kind: seeds.KindImport, State: seeds.StateSwapped, At: time.Now().UTC()}
	})
	if b := shopRec(t, fx, "a.example.com").Seed.MoveBlock(); b == "" {
		t.Fatal("the fixture's seed does not block a move")
	}
	piBeat(t, fx, "pi-1", true, time.Now().Add(-21*time.Minute), release.FleetBoxLabelFloor)
	relabelPass(t, fx)
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-1" {
		t.Fatalf("an import in flight moved to %q", r.FleetBox)
	}
}

func TestBelowFloorBoxPausesAndAlerts(t *testing.T) {
	fx, token, reg := fleetBoxWorld(t, "code-rl-floor", "pi-1", "pi-2", "pi-3")
	putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	putFleetRecord(t, fx, "shop", "b.example.com", nil)
	labelOn(t, fx, reg, "b.example.com", "pi-2")
	wantLabel(t, shopRec(t, fx, "b.example.com"), "pi-2") // labels exist now

	piBeat(t, fx, "pi-1", true, time.Now().Add(-21*time.Minute), release.FleetBoxLabelFloor) // lost
	piBeat(t, fx, "pi-3", true, time.Now(), "v0.32.0")                                       // rolled back
	var logs bytes.Buffer
	restore := captureLogTo(&logs)
	relabelPass(t, fx)
	restore()
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-1" {
		t.Fatalf("a paused fleet moved a to %q", r.FleetBox)
	}
	if out := logs.String(); !strings.Contains(out, "ERROR") || !strings.Contains(out, "pi-3") || !strings.Contains(out, "v0.32.0") {
		t.Fatalf("no alert naming the fleet, box and release:\n%s", out)
	}
	if !fleetListPaused(t, fx, token) {
		t.Fatal("fleets ls does not show labels paused")
	}

	piBeat(t, fx, "pi-3", true, time.Now(), release.FleetBoxLabelFloor)
	relabelPass(t, fx)
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox == "pi-1" {
		t.Fatal("a resumed fleet did not move a off the lost box")
	}
	if fleetListPaused(t, fx, token) {
		t.Fatal("fleets ls still shows labels paused")
	}
}

// fleetListPaused reports whether `carlos fleets ls` shows fleet pi paused.
func fleetListPaused(t *testing.T, fx *consoleFixture, token string) bool {
	t.Helper()
	return fleetListLabels(t, fx, token) == fleetLabelsPaused
}

// fleetListLabels is fleet pi's labels_paused in `carlos fleets ls`: ""
// when the key is absent.
func fleetListLabels(t *testing.T, fx *consoleFixture, token string) string {
	t.Helper()
	code, _, raw := rawReq(t, http.MethodGet, fleetsURL(fx, fx.sqid), token, "")
	if code != http.StatusOK {
		t.Fatalf("fleets ls = %d %s", code, raw)
	}
	var out struct {
		Fleets []struct {
			Name         string `json:"name"`
			LabelsPaused string `json:"labels_paused"`
		} `json:"fleets"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("fleets ls body %s: %v", raw, err)
	}
	for _, f := range out.Fleets {
		if f.Name == "pi" {
			return f.LabelsPaused
		}
	}
	t.Fatalf("fleets ls has no fleet pi: %s", raw)
	return ""
}

// failListStore fails every listing under prefix.
type failListStore struct {
	release.Store
	prefix string
}

func (f failListStore) List(ctx context.Context, prefix string) ([]string, error) {
	if strings.HasPrefix(prefix, f.prefix) {
		return nil, errors.New("injected listing failure")
	}
	return f.Store.List(ctx, prefix)
}

// Review fix round 1, P2: a heartbeat that cannot be read never reads as
// "not paused". A box below the floor whose report fails to read, and a
// listing that fails, both show unknown; a readable box below the floor
// still shows paused beside an unreadable one.
func TestLabelsPausedIsUnknownWhenReportsCannotBeRead(t *testing.T) {
	fx, token, reg := fleetBoxWorld(t, "code-rl-unknown", "pi-1", "pi-2", "pi-3")
	putFleetRecord(t, fx, "shop", "a.example.com", nil)
	labelOn(t, fx, reg, "a.example.com", "pi-1") // pi-1 holds a label: the fleet has labels
	if got := fleetListLabels(t, fx, token); got != "" {
		t.Fatalf("a current fleet shows labels_paused %q; want it absent", got)
	}
	piBeat(t, fx, "pi-3", true, time.Now(), "v0.32.0")
	base := fx.srv.cfg.Releases
	fx.srv.cfg.Releases = &failGetStore{Store: base, key: "fleets/pi/status/boxes/pi-3.json"}
	if got := fleetListLabels(t, fx, token); got != fleetLabelsUnknown {
		t.Fatalf("with the below-floor box's report unreadable, labels_paused = %q; want %q", got, fleetLabelsUnknown)
	}
	fx.srv.cfg.Releases = failListStore{Store: base, prefix: "fleets/pi/status/boxes/"}
	if got := fleetListLabels(t, fx, token); got != fleetLabelsUnknown {
		t.Fatalf("with the heartbeat listing failing, labels_paused = %q; want %q", got, fleetLabelsUnknown)
	}
	fx.srv.cfg.Releases = &failGetStore{Store: base, key: "fleets/pi/status/boxes/pi-2.json"}
	if got := fleetListLabels(t, fx, token); got != fleetLabelsPaused {
		t.Fatalf("pi-3 readable and below the floor, pi-2 unreadable: labels_paused = %q; want %q", got, fleetLabelsPaused)
	}
}

// Branch review R1, P2-1: a registered active box with no report at all
// (attached and never heard from, or silent past the listing's horizon)
// is missing version evidence, so LABELS PAUSED reads unknown, never "not
// paused". A box positively observed below the floor still reads paused
// beside it.
func TestLabelsPausedIsUnknownWhenABoxHasNoReport(t *testing.T) {
	fx, token, reg := fleetBoxWorld(t, "code-rl-unheard", "pi-1", "pi-2")
	putFleetRecord(t, fx, "shop", "a.example.com", nil)
	labelOn(t, fx, reg, "a.example.com", "pi-1") // pi-1 holds a label: the fleet has labels
	if got := fleetListLabels(t, fx, token); got != "" {
		t.Fatalf("a current fleet shows labels_paused %q; want it absent", got)
	}
	registerFleetBox(t, reg, "pi", "pi-3") // attached, never reported
	if got := fleetListLabels(t, fx, token); got != fleetLabelsUnknown {
		t.Fatalf("with pi-3 registered and never reported, labels_paused = %q; want %q", got, fleetLabelsUnknown)
	}
	piBeat(t, fx, "pi-2", true, time.Now(), "v0.32.0")
	if got := fleetListLabels(t, fx, token); got != fleetLabelsPaused {
		t.Fatalf("pi-2 below the floor, pi-3 unheard: labels_paused = %q; want %q", got, fleetLabelsPaused)
	}
}

// Branch review R1, P2-2: a labelled fleet that shrinks to one active box
// still has its version evidence read, so a rollback of that box below the
// floor pauses the fleet and raises the alert. Activation still needs two
// boxes.
func TestOneBoxLabelledFleetStillAlertsOnRollback(t *testing.T) {
	fx, token, reg := fleetBoxWorld(t, "code-rl-onebox", "pi-1", "pi-2")
	putFleetRecord(t, fx, "shop", "a.example.com", nil)
	labelOn(t, fx, reg, "a.example.com", "pi-1")
	wantLabel(t, shopRec(t, fx, "a.example.com"), "pi-1")
	// pi-2 never held a label: it detaches at once, leaving pi-1 alone.
	if code, raw := detachAPI(t, fx, token, "pi-2", false); code != http.StatusOK {
		t.Fatalf("detach pi-2 = %d %s", code, raw)
	}
	if b := boxRow(t, reg, "pi-2"); b.Status != "detached" {
		t.Fatalf("pi-2 %+v; want detached", b)
	}
	piBeat(t, fx, "pi-1", true, time.Now(), "v0.32.0") // rolled back
	var logs bytes.Buffer
	restore := captureLogTo(&logs)
	relabelPass(t, fx)
	restore()
	if out := logs.String(); !strings.Contains(out, "ERROR") || !strings.Contains(out, "pi-1") || !strings.Contains(out, "v0.32.0") {
		t.Fatalf("no alert for the one-box fleet's rollback:\n%s", out)
	}
	if got := fleetListLabels(t, fx, token); got != fleetLabelsPaused {
		t.Fatalf("labels_paused = %q; want %q", got, fleetLabelsPaused)
	}
	wantLabel(t, shopRec(t, fx, "a.example.com"), "pi-1")
	v, err := fx.srv.loadFleetViewAt(context.Background(), "pi", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if v.Active || v.labelActive() {
		t.Fatal("a one-box fleet reads as active for labelling")
	}
}

// drainURL is the drain door for box label of fleet pi.
func drainURL(fx *consoleFixture, label string) string {
	return fleetsURL(fx, fx.sqid) + "/pi/boxes/" + label + "/drain"
}

func TestDrainMovesEverythingOrNothing(t *testing.T) {
	fx, token, reg := fleetBoxWorld(t, "code-rl-drain", "pi-1", "pi-2")
	placeBlog(t, fx)
	putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	putFleetRecord(t, fx, "blog", "b.example.com", func(r *provision.Record) {
		alwaysOn := false
		r.FleetBox, r.Runtime, r.Hibernate = "pi-1", provision.RuntimeRootfsV1, &alwaysOn
	})
	piBeat(t, fx, "pi-2", false, time.Now(), release.FleetBoxLabelFloor) // not rootfs-ready
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs

	code, _, raw := rawAccept(t, http.MethodPost, drainURL(fx, "pi-1"), token, `{}`)
	if code != http.StatusConflict || errorOf(t, raw) != msgDrainStrandsApps("pi", "pi-1", []string{"blog"}) {
		t.Fatalf("drain with a stranded record = %d %s; want 409 naming blog", code, raw)
	}
	if n := cs.recordPuts(); n != 0 {
		t.Fatalf("a refused drain wrote %d records", n)
	}
	if b := boxRow(t, reg, "pi-1"); b.DrainingSince != 0 {
		t.Fatalf("a refused drain marked the box draining: %+v", b)
	}

	piBeat(t, fx, "pi-2", true, time.Now(), release.FleetBoxLabelFloor)
	if code, _, raw := rawAccept(t, http.MethodPost, drainURL(fx, "pi-1"), token, `{}`); code != http.StatusOK {
		t.Fatalf("drain = %d %s", code, raw)
	}
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-2" || !r.FleetBoxMoved {
		t.Fatalf("a after the drain: %+v", r)
	}
	if r, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "blog", "b.example.com"); err != nil || r.FleetBox != "pi-2" {
		t.Fatalf("b after the drain: %+v, %v", r, err)
	}
	b := boxRow(t, reg, "pi-1")
	if b.DrainingSince == 0 || b.Status != "active" {
		t.Fatalf("drained box %+v; want active and draining", b)
	}
	// No new assignment goes to a draining box.
	v, err := fx.srv.loadFleetView(context.Background(), "pi")
	if err != nil {
		t.Fatal(err)
	}
	if got := v.chooseDestination(false, "pi-2"); got != "" {
		t.Fatalf("a draining box was chosen: %q", got)
	}
}

// Rule 11 and ruling 3: a record the platform does not run, and an HA
// record, cannot move; the drain names their apps and changes nothing. An
// unlabelled record runs on every box, so it strands the drain too.
func TestDrainRefusesAnUnmanagedRecord(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(*provision.Record)
	}{
		{"addr", func(r *provision.Record) { r.Addr = "127.0.0.1:9000" }},
		{"ha", func(r *provision.Record) { r.HA = true; r.FleetBox = "pi-1" }},
		{"unlabelled", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx, _, reg := fleetBoxWorld(t, "code-rl-unmanaged-"+tc.name, "pi-1", "pi-2")
			placeBlog(t, fx)
			putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
			putFleetRecord(t, fx, "blog", "x.example.com", tc.mut)
			stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-1", nil)
			if err != nil || len(stuck) != 1 || stuck[0] != "blog" {
				t.Fatalf("drainBox = %v, %v; want blog stranded", stuck, err)
			}
			if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-1" {
				t.Fatalf("a refused drain moved a to %q", r.FleetBox)
			}
			if b := boxRow(t, reg, "pi-1"); b.DrainingSince != 0 {
				t.Fatal("a refused drain marked the box draining")
			}
		})
	}
	if movable(provision.Record{HA: true}) {
		t.Fatal("movable admits an HA record")
	}
}

// blogRecBytes is the raw object of blog's record of h.
func blogRecBytes(t *testing.T, fx *consoleFixture, h string) []byte {
	t.Helper()
	b, _, err := fx.rel.Get(context.Background(), provision.RecordKey(fx.sqid, "blog", h))
	if err != nil {
		t.Fatalf("read blog's record of %s: %v", h, err)
	}
	return b
}

// #1008 T9 finding 1: an app in the Trash blocked every drain of its
// fleet until it purged. An unlabelled record of an app whose marker is
// read and whose production flag is clear is not served by any box, is
// still carried by every other box, and comes back on restore, so it no
// longer holds the drain. Its record is not written.
func TestDrainSkipsATrashedAppsUnlabelledRecord(t *testing.T) {
	ctx := context.Background()
	fx, _, reg := fleetBoxWorld(t, "code-rl-drain-trash", "pi-1", "pi-2")
	placeBlog(t, fx)
	putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	putFleetRecord(t, fx, "blog", "x.example.com", nil) // unlabelled: every box carries it
	before := blogRecBytes(t, fx, "x.example.com")      // raw object bytes, for "not written"

	// Baseline: live, it strands the drain (as TestDrainRefusesAnUnmanagedRecord/unlabelled).
	if stuck, err := fx.srv.drainBox(ctx, "pi", "pi-1", nil); err != nil || !slices.Equal(stuck, []string{"blog"}) {
		t.Fatalf("live: drainBox = %v, %v; want blog stranded", stuck, err)
	}
	if err := release.TrashApp(ctx, fx.rel, fx.sqid, "blog", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	stuck, err := fx.srv.drainBox(ctx, "pi", "pi-1", nil)
	if err != nil || len(stuck) != 0 {
		t.Fatalf("trashed: drainBox = %v, %v; want nothing stranded", stuck, err)
	}
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-2" || !r.FleetBoxMoved {
		t.Fatalf("shop's record after the drain: %+v; want moved to pi-2", r)
	}
	if b := boxRow(t, reg, "pi-1"); b.DrainingSince == 0 {
		t.Fatal("the drain did not mark pi-1 draining")
	}
	if got := blogRecBytes(t, fx, "x.example.com"); !bytes.Equal(got, before) {
		t.Fatalf("the trashed app's record was written:\n%s\nwant\n%s", got, before)
	}
	// Restore keeps working: the marker goes and the record is there,
	// unlabelled, on the fleet, for the remaining boxes to mint.
	if err := release.RestoreApp(ctx, fx.rel, fx.sqid, "blog"); err != nil {
		t.Fatal(err)
	}
	r, err := provision.GetRecord(ctx, fx.rel, fx.sqid, "blog", "x.example.com")
	if err != nil || r.Retired || r.Region != "fleet/pi" {
		t.Fatalf("after restore: %+v, %v; want the record kept on fleet/pi", r, err)
	}
	wantNoLabel(t, r)
}

// Fix round 1 (review P1): the excuse needs a box that stays. On a
// one-box fleet a trashed app's unlabelled record still strands the drain,
// since a restore racing the drain would leave the instance on no box. The
// trash state is not even read there.
func TestDrainOfTheLastBoxStillRefusesATrashedApp(t *testing.T) {
	ctx := context.Background()
	fx, _, reg := fleetBoxWorld(t, "code-rl-trash-last", "pi-1")
	placeBlog(t, fx)
	putFleetRecord(t, fx, "blog", "x.example.com", nil)
	if err := release.TrashApp(ctx, fx.rel, fx.sqid, "blog", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs
	stuck, err := fx.srv.drainBox(ctx, "pi", "pi-1", nil)
	if err != nil || !slices.Equal(stuck, []string{"blog"}) {
		t.Fatalf("drainBox = %v, %v; want blog stranded", stuck, err)
	}
	if n := cs.recordPuts(); n != 0 {
		t.Fatalf("a refused drain wrote %d records", n)
	}
	if n := cs.getsOf(release.AppTombstoneKey(fx.sqid, "blog")); n != 0 {
		t.Fatalf("the trash marker was read %d times with no box to stay", n)
	}
	if b := boxRow(t, reg, "pi-1"); b.DrainingSince != 0 {
		t.Fatal("a refused drain marked the box draining")
	}
}

// restoreOnGet restores app blog (deletes its trash marker) once, just
// after the first read of key: a restore landing between the drain's trash
// read and the drain's end.
type restoreOnGet struct {
	release.Store
	key  string
	fx   *consoleFixture
	done bool
}

func (r *restoreOnGet) Get(ctx context.Context, key string) ([]byte, string, error) {
	body, etag, err := r.Store.Get(ctx, key)
	if key == r.key && !r.done {
		r.done = true
		if rerr := release.RestoreApp(ctx, r.fx.rel, r.fx.sqid, "blog"); rerr != nil {
			return nil, "", rerr
		}
	}
	return body, etag, err
}

// Fix round 1 (review P1), the race: blog is restored after the drain read
// its trash marker and before the drain ends. The drain still succeeds,
// excusing the record, and that is safe: the record was not written, so it
// is still unlabelled on the fleet, and the surviving box pi-2 is one a
// record can be on, so the restored instance is carried by pi-2.
func TestDrainRacingARestoreLeavesTheInstanceOnTheSurvivor(t *testing.T) {
	ctx := context.Background()
	fx, _, reg := fleetBoxWorld(t, "code-rl-trash-race", "pi-1", "pi-2")
	placeBlog(t, fx)
	putFleetRecord(t, fx, "blog", "x.example.com", nil)
	before := blogRecBytes(t, fx, "x.example.com")
	if err := release.TrashApp(ctx, fx.rel, fx.sqid, "blog", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	race := &restoreOnGet{Store: fx.rel, key: release.AppTombstoneKey(fx.sqid, "blog"), fx: fx}
	fx.srv.cfg.Releases = race
	stuck, err := fx.srv.drainBox(ctx, "pi", "pi-1", nil)
	if err != nil || len(stuck) != 0 {
		t.Fatalf("drainBox = %v, %v; want nothing stranded", stuck, err)
	}
	if !race.done {
		t.Fatal("the drain never read the trash marker, so the witness proves nothing")
	}
	if tomb, err := release.ReadAppTombstone(ctx, fx.rel, fx.sqid, "blog"); err != nil || tomb != nil {
		t.Fatalf("blog is still in the trash (%v, %v); the restore did not land", tomb, err)
	}
	if b := boxRow(t, reg, "pi-1"); b.DrainingSince == 0 {
		t.Fatal("the drain did not mark pi-1 draining")
	}
	if got := blogRecBytes(t, fx, "x.example.com"); !bytes.Equal(got, before) {
		t.Fatalf("the excused record was written:\n%s\nwant\n%s", got, before)
	}
	r, err := provision.GetRecord(ctx, fx.rel, fx.sqid, "blog", "x.example.com")
	if err != nil || r.Retired || r.Region != "fleet/pi" {
		t.Fatalf("after the race: %+v, %v; want the record kept on fleet/pi", r, err)
	}
	wantNoLabel(t, r) // unlabelled: every box of the fleet carries it
	v, err := fx.srv.loadFleetView(ctx, "pi")
	if err != nil {
		t.Fatal(err)
	}
	_, stateless, err := fx.srv.movableVerified(ctx, *r)
	if err != nil {
		t.Fatal(err)
	}
	if to := v.chooseMoveDestination(r.Runtime == provision.RuntimeRootfsV1, stateless, "pi-1", nil); to != "pi-2" {
		t.Fatalf("the restored instance's survivor = %q; want pi-2, able to run it (stateless %v): %+v", to, stateless, v.Boxes)
	}
}

// Fix round 2 (review P1): the survivor must be able to run the release a
// restore brings back. shop's trashed always-on stateless record is
// unlabelled; pi-1 is at the stateless runtime floor, pi-2 only at the
// label floor. Draining pi-1 would leave a restored shop on a box that
// cannot run it, so the drain refuses, naming shop, and writes nothing.
func TestDrainRefusesATrashedStatelessRecordWithNoCapableSurvivor(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	fx, _, reg := fleetBoxWorld(t, "code-rl-trash-stateless", "pi-1", "pi-2")
	shipStatelessFloorRelease(t, fx, "shop", "v1")
	if err := release.Promote(ctx, fx.rel, fx.priv, fx.sqid, "shop", "edge", "v1"); err != nil {
		t.Fatal(err)
	}
	piBeat(t, fx, "pi-1", true, now, release.StatelessRuntimeFloor)
	piBeat(t, fx, "pi-2", true, now, release.FleetBoxLabelFloor)
	putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) {
		r.Channel, r.Hibernate = "edge", new(bool) // always-on, unlabelled
	})
	if err := release.TrashApp(ctx, fx.rel, fx.sqid, "shop", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, stateless, err := fx.srv.movableVerified(ctx, *shopRec(t, fx, "a.example.com")); err != nil || !stateless {
		t.Fatalf("movableVerified: stateless %v, %v; the witness needs a stateless release", stateless, err)
	}
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs
	stuck, err := fx.srv.drainBox(ctx, "pi", "pi-1", nil)
	if err != nil || !slices.Equal(stuck, []string{"shop"}) {
		t.Fatalf("drainBox = %v, %v; want shop stranded", stuck, err)
	}
	if n := cs.recordPuts(); n != 0 {
		t.Fatalf("a refused drain wrote %d records", n)
	}
	if b := boxRow(t, reg, "pi-1"); b.DrainingSince != 0 {
		t.Fatal("a refused drain marked the box draining")
	}
}

// The excuse is the box's own removable test (marker and production flag
// both positively read, the flag clear) and covers unlabelled records
// only. A trashed app the boxes still serve, or whose state cannot be
// read, or whose record is labelled and cannot move, still strands the
// drain with nothing written.
func TestDrainStillRefusesATrashedAppTheBoxesServe(t *testing.T) {
	// overwrite replaces the object at key with body.
	overwrite := func(t *testing.T, fx *consoleFixture, key string, body []byte) {
		t.Helper()
		_, etag, err := fx.rel.Get(context.Background(), key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fx.rel.Put(context.Background(), key, body, etag); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name   string
		recMut func(*provision.Record)
		// before runs before blog is trashed (the production flag cannot be
		// set on a trashed app), after once it is.
		before, after func(t *testing.T, fx *consoleFixture)
	}{
		{"production", nil, func(t *testing.T, fx *consoleFixture) {
			if err := release.SetProduction(context.Background(), fx.rel, fx.priv, fx.sqid, "blog", true, "paul@keymail.dev"); err != nil {
				t.Fatal(err)
			}
		}, nil},
		{"unreadable marker", nil, nil, func(t *testing.T, fx *consoleFixture) {
			overwrite(t, fx, release.AppTombstoneKey(fx.sqid, "blog"), []byte(`{"schema":2}`))
		}},
		{"unreadable flag", nil, nil, func(t *testing.T, fx *consoleFixture) {
			if _, err := fx.rel.Put(context.Background(), release.ProductionKey(fx.sqid, "blog"), []byte("not a flag"), ""); err != nil {
				t.Fatal(err)
			}
		}},
		{"labelled and unmovable", func(r *provision.Record) { r.FleetBox, r.Addr = "pi-1", "127.0.0.1:9000" }, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			fx, _, reg := fleetBoxWorld(t, "code-rl-trash-served-"+strings.ReplaceAll(tc.name, " ", "-"), "pi-1", "pi-2")
			if !fx.srv.cfg.ReleasePub.Equal(fx.pub) {
				t.Fatal("the fixture's console does not hold the release root's public key")
			}
			placeBlog(t, fx)
			putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
			putFleetRecord(t, fx, "blog", "x.example.com", tc.recMut)
			if tc.before != nil {
				tc.before(t, fx)
			}
			if err := release.TrashApp(ctx, fx.rel, fx.sqid, "blog", "paul@keymail.dev", time.Now()); err != nil {
				t.Fatal(err)
			}
			if tc.after != nil {
				tc.after(t, fx)
			}
			cs := newCountStore(fx.rel)
			fx.srv.cfg.Releases = cs
			stuck, err := fx.srv.drainBox(ctx, "pi", "pi-1", nil)
			if err != nil || !slices.Equal(stuck, []string{"blog"}) {
				t.Fatalf("drainBox = %v, %v; want blog stranded", stuck, err)
			}
			if n := cs.recordPuts(); n != 0 {
				t.Fatalf("a refused drain wrote %d records", n)
			}
			if b := boxRow(t, reg, "pi-1"); b.DrainingSince != 0 {
				t.Fatal("a refused drain marked the box draining")
			}
		})
	}
}

// The trash state is read only for an app with an unlabelled record on the
// fleet, and once per app per drain however many such records it has.
func TestDrainReadsTrashStateOnlyForUnlabelledApps(t *testing.T) {
	fx, _, _ := fleetBoxWorld(t, "code-rl-trash-reads", "pi-1", "pi-2")
	placeBlog(t, fx)
	putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	putFleetRecord(t, fx, "shop", "b.example.com", nil)
	putFleetRecord(t, fx, "shop", "c.example.com", nil)
	putFleetRecord(t, fx, "blog", "x.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs
	if _, err := fx.srv.drainBox(context.Background(), "pi", "pi-1", nil); err != nil {
		t.Fatal(err)
	}
	if n := cs.getsOf(release.AppTombstoneKey(fx.sqid, "blog")); n != 0 {
		t.Fatalf("blog, with no unlabelled record, had its trash marker read %d times", n)
	}
	if n := cs.getsOf(release.AppTombstoneKey(fx.sqid, "shop")); n != 1 {
		t.Fatalf("shop's trash marker was read %d times; want once for its two unlabelled records", n)
	}
}

// drainedPi1 is a world where pi-1 held a.example.com and was drained: its
// record is on pi-2 and pi-1 is draining.
func drainedPi1(t *testing.T, code string) (*consoleFixture, string, *registry.Registry) {
	t.Helper()
	fx, token, reg := fleetBoxWorld(t, code, "pi-1", "pi-2")
	putFleetRecord(t, fx, "shop", "a.example.com", nil)
	labelOn(t, fx, reg, "a.example.com", "pi-1")
	wantLabel(t, shopRec(t, fx, "a.example.com"), "pi-1")
	if code, _, raw := rawAccept(t, http.MethodPost, drainURL(fx, "pi-1"), token, `{}`); code != http.StatusOK {
		t.Fatalf("drain = %d %s", code, raw)
	}
	return fx, token, reg
}

// detachAPI detaches label through the CLI door, confirming the machine
// is terminated when terminated is set.
func detachAPI(t *testing.T, fx *consoleFixture, token, label string, terminated bool) (int, string) {
	t.Helper()
	body := `{}`
	if terminated {
		body = `{"terminated":true}`
	}
	code, _, raw := rawAccept(t, http.MethodPost, fleetsURL(fx, fx.sqid)+"/pi/boxes/"+label+"/detach", token, body)
	return code, raw
}

// detachPage detaches label through the owner's form, ticking Machine
// terminated when terminated is set, and answers the flash the fleet page
// then shows.
func detachPage(t *testing.T, fx *consoleFixture, label string, terminated bool) string {
	t.Helper()
	c := newBrowser(t)
	signUp(t, fx, c, "code-rl-page-"+label+"-"+strings.ReplaceAll(t.Name(), "/", "-"))
	csrf := sessionToken(t, fx, c)
	form := url.Values{"csrf": {csrf}, "label": {label}}
	if terminated {
		form.Set("terminated", "true")
	}
	st, loc, _ := postForm(t, c, fx.u("/fleets/pi/detach"), form)
	if st != http.StatusSeeOther || loc != fx.path("/fleets/pi") {
		t.Fatalf("page detach = %d -> %q", st, loc)
	}
	_, _, body := get(t, c, fx.u("/fleets/pi"))
	return body
}

// The removal rule (rule 5, Paul 2026-10-31): a box the console placed
// instances on is detached only with the confirmation that its machine is
// terminated, at both doors. Without it the doors refuse and say to drain
// first and detach with the confirmation once the machine is gone. The
// box's reports play no part: a drained box with an empty report is
// refused without it, and a box still holding a lease is detached with it.
func TestBothDetachDoorsNeedTerminated(t *testing.T) {
	for _, door := range []string{"api", "page"} {
		t.Run(door, func(t *testing.T) {
			fx, token, reg := drainedPi1(t, "code-rl-doors-"+door)
			detach := func(terminated bool) (ok bool, said string) {
				if door == "api" {
					code, raw := detachAPI(t, fx, token, "pi-1", terminated)
					if code == http.StatusConflict {
						return false, errorOf(t, raw)
					}
					return code == http.StatusOK, raw
				}
				body := detachPage(t, fx, "pi-1", terminated)
				return strings.Contains(body, "Detached pi/pi-1."), body
			}
			refusal := msgDetachNotDrained("pi", "pi-1")
			if door == "page" {
				refusal = msgDetachNotDrainedPage("pi", "pi-1")
			}
			// Drained, and its newest report shows nothing: still refused.
			beat(t, fx, "pi-1", time.Now().Add(3*time.Minute), nil)
			if ok, said := detach(false); ok || !strings.Contains(said, refusal) {
				t.Fatalf("detach of a drained box without terminated: ok %v\n%s", ok, said)
			}
			if b := boxRow(t, reg, "pi-1"); b.Status != "active" {
				t.Fatal("a refused detach detached the box")
			}
			if ok, said := detach(true); !ok {
				t.Fatalf("detach with terminated refused:\n%s", said)
			}
			if b := boxRow(t, reg, "pi-1"); b.Status != "detached" {
				t.Fatalf("box %+v; want detached", b)
			}
		})
	}
	// A box never named on a record detaches at once, at either door,
	// without the confirmation.
	fx, token, reg := fleetBoxWorld(t, "code-rl-doors-fresh", "pi-1", "pi-2", "pi-3")
	if code, raw := detachAPI(t, fx, token, "pi-2", false); code != http.StatusOK {
		t.Fatalf("API detach of a box that held nothing = %d %s", code, raw)
	}
	if body := detachPage(t, fx, "pi-3", false); !strings.Contains(body, "Detached pi/pi-3.") {
		t.Fatalf("page detach of a box that held nothing:\n%s", body)
	}
	if b := boxRow(t, reg, "pi-3"); b.Status != "detached" {
		t.Fatalf("box %+v; want detached", b)
	}
}

// The refusals say what to do: drain first, then detach with the
// confirmation once the machine is terminated.
func TestDetachRefusalSaysDrainThenTerminated(t *testing.T) {
	for _, msg := range []string{msgDetachNotDrained("pi", "pi-1"), msgDetachNotDrainedPage("pi", "pi-1")} {
		if !strings.Contains(msg, "carlos fleets drain pi pi-1") {
			t.Fatalf("refusal %q does not say to drain first", msg)
		}
		if strings.ContainsAny(msg, "\u2014\u2013") {
			t.Fatalf("refusal %q has a dash", msg)
		}
	}
	if m := msgDetachNotDrained("pi", "pi-1"); !strings.Contains(m, "carlos fleets detach-box --terminated pi pi-1") {
		t.Fatalf("CLI refusal %q does not name --terminated", m)
	}
	if m := msgDetachNotDrainedPage("pi", "pi-1"); !strings.Contains(m, "Machine terminated") {
		t.Fatalf("page refusal %q does not name the checkbox", m)
	}
}

// A silent box (its records already moved by the lost-box rule) is
// detached only with the confirmation too: once its machine is known to be
// gone, the operator says so.
func TestSilentBoxDetachesOnlyTerminated(t *testing.T) {
	fx, token, reg := fleetBoxWorld(t, "code-rl-silent", "pi-1", "pi-2")
	putFleetRecord(t, fx, "shop", "a.example.com", nil)
	labelOn(t, fx, reg, "a.example.com", "pi-1")
	piBeat(t, fx, "pi-1", true, time.Now().Add(-21*time.Minute), release.FleetBoxLabelFloor)
	relabelPass(t, fx)
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-2" {
		t.Fatalf("the silent box's record is on %q; want pi-2", r.FleetBox)
	}
	if code, raw := detachAPI(t, fx, token, "pi-1", false); code != http.StatusConflict || errorOf(t, raw) != msgDetachNotDrained("pi", "pi-1") {
		t.Fatalf("API detach of a silent box = %d %s; want 409", code, raw)
	}
	if body := detachPage(t, fx, "pi-1", false); !strings.Contains(body, msgDetachNotDrainedPage("pi", "pi-1")) {
		t.Fatalf("page detach of a silent box shows no refusal:\n%s", body)
	}
	if b := boxRow(t, reg, "pi-1"); b.Status != "active" {
		t.Fatalf("box %+v; want still attached", b)
	}
	if code, raw := detachAPI(t, fx, token, "pi-1", true); code != http.StatusOK {
		t.Fatalf("API detach of a silent box with terminated = %d %s", code, raw)
	}
	if b := boxRow(t, reg, "pi-1"); b.Status != "detached" {
		t.Fatalf("box %+v; want detached", b)
	}
}

// Review fix round 1, P1: a relabel that lands after the detach door is
// called and before it takes the fleet's lock names the box on a record.
// The door must see that and ask for the confirmation, at both doors. Since
// D2 the worker's only relabel is a move: a is on pi-2, pi-2 is lost, and
// the pass that lands before the lock moves a to pi-1, the box being
// detached.
func TestDetachSeesARelabelThatLandsBeforeTheLock(t *testing.T) {
	for _, door := range []string{"api", "page"} {
		t.Run(door, func(t *testing.T) {
			fx, token, reg := fleetBoxWorld(t, "code-rl-race-"+door, "pi-1", "pi-2")
			putFleetRecord(t, fx, "shop", "a.example.com", nil)
			labelOn(t, fx, reg, "a.example.com", "pi-2")
			piBeat(t, fx, "pi-2", true, time.Now().Add(-21*time.Minute), release.FleetBoxLabelFloor) // lost
			if b := boxRow(t, reg, "pi-1"); b.LabelledAt != 0 {
				t.Fatal("pi-1 is labelled before the race")
			}
			fx.srv.detachBeforeLock = func(fleet, label string) {
				fx.srv.detachBeforeLock = nil
				relabelPass(t, fx)
			}
			var refused bool
			if door == "api" {
				code, raw := detachAPI(t, fx, token, "pi-1", false)
				refused = code == http.StatusConflict && errorOf(t, raw) == msgDetachNotDrained("pi", "pi-1")
			} else {
				refused = strings.Contains(detachPage(t, fx, "pi-1", false), msgDetachNotDrainedPage("pi", "pi-1"))
			}
			if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-1" || !r.FleetBoxMoved {
				t.Fatalf("record on %q (moved %v); want moved to pi-1 before the lock", r.FleetBox, r.FleetBoxMoved)
			}
			if !refused {
				t.Fatal("the detach passed on the box as it read it before the relabel")
			}
			if b := boxRow(t, reg, "pi-1"); b.Status != "active" {
				t.Fatalf("box %+v; want still attached", b)
			}
		})
	}
}

// Global Constraints, request budget: an idle labelled fleet costs one
// heartbeat listing and one read per box, the deployment's listing, one
// instance and one sidecar listing per placed app, no record reads and no
// writes.
func TestIdlePassCostsTheBudget(t *testing.T) {
	fx, _, _ := fleetBoxWorld(t, "code-rl-budget", "pi-1", "pi-2")
	putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	putFleetRecord(t, fx, "shop", "b.example.com", func(r *provision.Record) { r.FleetBox = "pi-2" })
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs
	relabelPass(t, fx) // warms the inventory
	cs.reset()
	relabelPass(t, fx)
	if n := cs.listsOf("fleets/pi/status/boxes/"); n != 1 {
		t.Fatalf("an idle pass listed pi's heartbeats %d times; want once", n)
	}
	for _, b := range []string{"pi-1", "pi-2"} {
		if n := cs.getsOf("fleets/pi/status/boxes/" + b + ".json"); n != 1 {
			t.Fatalf("an idle pass read %s's heartbeat %d times; want once", b, n)
		}
	}
	if n := cs.listsOf("status/boxes/"); n != 1 {
		t.Fatalf("an idle pass listed the platform's heartbeats %d times; want once", n)
	}
	if l, s := cs.listsOf(provision.RecordsPrefix(fx.sqid, "shop")), cs.listsOf(provision.SidecarsPrefix(fx.sqid, "shop")); l != 1 || s != 1 {
		t.Fatalf("an idle pass listed shop's instances %d and sidecars %d times; want once each", l, s)
	}
	if n := cs.recordGets(fx.sqid, "shop"); n != 0 {
		t.Fatalf("an idle pass read %d records; want none", n)
	}
	cs.mu.Lock()
	puts := len(cs.puts)
	var bindingGets int
	for k, v := range cs.gets {
		if strings.Contains(k, "/bindings/") {
			bindingGets += v
		}
	}
	cs.mu.Unlock()
	if puts != 0 || bindingGets != 0 {
		t.Fatalf("an idle pass made %d writes and %d binding reads; want none", puts, bindingGets)
	}
}

// Review fix round 1, P2: with lifetimes on, a warm idle pass still judges
// every record, one incarnation-slot read each, and reads no record body;
// a slot that cannot be read makes the pass write nothing for the fleet,
// though a record is on a lost box and would otherwise move.
func TestIdlePassJudgesEveryRecord(t *testing.T) {
	fx, _, _ := fleetBoxWorld(t, "code-rl-budget-lifetimes", "pi-1", "pi-2")
	hosts := []string{"a.example.com", "b.example.com", "c.example.com"}
	for i, h := range hosts {
		box := []string{"pi-1", "pi-2", "pi-2"}[i]
		putFleetRecord(t, fx, "shop", h, func(r *provision.Record) { r.FleetBox, r.Incarnation = box, 1 })
		writeSlot(t, fx.rel, h, provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: fx.sqid, App: "shop"})
	}
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs
	ctx := provision.WithLifetimes(context.Background(), provision.NewLifetimeJudge())
	pass := func() {
		t.Helper()
		if err := fx.srv.fleetRelabelPass(ctx, time.Now()); err != nil {
			t.Fatalf("relabel pass: %v", err)
		}
	}
	pass() // cold
	cs.reset()
	pass() // warm
	if r, sl := cs.recordGets(fx.sqid, "shop"), cs.slotGets(); r != 0 || sl != len(hosts) {
		t.Fatalf("a warm judged pass read %d records and %d slots; want 0 and one slot per record (%d)", r, sl, len(hosts))
	}
	if n := cs.recordPuts(); n != 0 {
		t.Fatalf("an idle judged pass wrote %d records", n)
	}

	// pi-1 is lost, so a would move; b's slot cannot be read.
	piBeat(t, fx, "pi-1", true, time.Now().Add(-21*time.Minute), release.FleetBoxLabelFloor)
	fx.srv.cfg.Releases = &failGetStore{Store: cs, key: provision.HostIncarnationKey("b.example.com")}
	cs.reset()
	pass()
	if n := cs.recordPuts(); n != 0 {
		t.Fatalf("a pass with an unreadable slot wrote %d records; want none", n)
	}
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-1" {
		t.Fatalf("a moved to %q while b's slot was unreadable", r.FleetBox)
	}
	// The slot reads again: the move the pass held back is made.
	fx.srv.cfg.Releases = cs
	pass()
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-2" {
		t.Fatalf("a is on %q once every slot reads; want pi-2", r.FleetBox)
	}
}

// The drain and the worker are off on a host-claim console, where no claim
// operation gates their record writes.
func TestDrainRefusedOnAHostClaimConsole(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-rl-claim", "pi-1", "pi-2")
	fx.srv.cfg.HostClaim = true
	code, _, raw := rawAccept(t, http.MethodPost, drainURL(fx, "pi-1"), token, `{}`)
	if code != http.StatusConflict || errorOf(t, raw) != claimFleetDrainUnsupportedMsg {
		t.Fatalf("drain on a host-claim console = %d %s", code, raw)
	}
	if _, err := fx.srv.drainBox(context.Background(), "pi", "pi-1", nil); !errors.Is(err, errFleetDrainHostClaim) {
		t.Fatalf("drainBox on a host-claim console = %v", err)
	}
}

// R3 (#1008 option B): the relabel worker and the drain verify an
// always-on stateless binary against its selected manifest, so a labelled
// one-copy stateless record moves off a lost or draining box like any
// other. shop's edge channel heads a stateless binary release, v1.

// statelessShopWorld is fleetBoxWorld with pi-1 and pi-2 beating at now
// at the stateless runtime floor, shop's edge head a stateless binary v1,
// and an always-on binary record of shop at a.example.com labelled pi-1,
// on channel.
func statelessShopWorld(t *testing.T, code, channel string, now time.Time) (*consoleFixture, *registry.Registry) {
	t.Helper()
	return statelessShopWorldOn(t, code, channel, now, map[string]string{"pi-1": release.StatelessRuntimeFloor, "pi-2": release.StatelessRuntimeFloor})
}

// statelessShopWorldOn is statelessShopWorld whose boxes (pi-1 among them)
// beat at now at the releases in beats.
func statelessShopWorldOn(t *testing.T, code, channel string, now time.Time, beats map[string]string) (*consoleFixture, *registry.Registry) {
	t.Helper()
	labels := slices.Sorted(maps.Keys(beats))
	fx, _, reg := fleetBoxWorld(t, code, labels...)
	shipStatelessFloorRelease(t, fx, "shop", "v1")
	if err := release.Promote(context.Background(), fx.rel, fx.priv, fx.sqid, "shop", "edge", "v1"); err != nil {
		t.Fatal(err)
	}
	for _, b := range labels {
		piBeat(t, fx, b, true, now, beats[b])
	}
	putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) {
		r.Channel, r.Hibernate, r.FleetBox = channel, new(bool), "pi-1"
	})
	return fx, reg
}

func TestLostBoxMovesAnAlwaysOnStatelessRecord(t *testing.T) {
	now := time.Now()
	fx, _ := statelessShopWorld(t, "code-r3-lost", "edge", now)
	piBeat(t, fx, "pi-1", true, now.Add(-21*time.Minute), release.FleetBoxLabelFloor)
	if err := fx.srv.RunFleetRelabelPass(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-2" || !r.FleetBoxMoved {
		t.Fatalf("an always-on stateless record on a lost box: %+v; want moved to pi-2", r)
	}
}

func TestDrainMovesAnAlwaysOnStatelessRecord(t *testing.T) {
	fx, reg := statelessShopWorld(t, "code-r3-drain", "edge", time.Now())
	stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-1", nil)
	if err != nil || len(stuck) != 0 {
		t.Fatalf("drainBox = %v, %v; want nothing stranded", stuck, err)
	}
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-2" || !r.FleetBoxMoved {
		t.Fatalf("an always-on stateless record after the drain: %+v; want moved to pi-2", r)
	}
	if b := boxRow(t, reg, "pi-1"); b.DrainingSince == 0 {
		t.Fatal("the drain did not mark pi-1 draining")
	}
}

// A stateless release needs a box at the stateless runtime floor
// (release.StatelessRuntimeFloor), above the label floor. A lost or
// drained always-on stateless record moves only to such a box: pi-2 is at
// the label floor alone and would win the tie on its label, so the record
// goes to pi-3 (M1 review Astra P1-1).
func TestStatelessMoveSkipsABoxBelowTheRuntimeFloor(t *testing.T) {
	beats := map[string]string{"pi-1": release.StatelessRuntimeFloor, "pi-2": release.FleetBoxLabelFloor, "pi-3": release.StatelessRuntimeFloor}
	t.Run("lost box", func(t *testing.T) {
		now := time.Now()
		fx, _ := statelessShopWorldOn(t, "code-r3-floor-lost", "edge", now, beats)
		piBeat(t, fx, "pi-1", true, now.Add(-21*time.Minute), release.StatelessRuntimeFloor)
		if err := fx.srv.RunFleetRelabelPass(context.Background(), now); err != nil {
			t.Fatal(err)
		}
		if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-3" || !r.FleetBoxMoved {
			t.Fatalf("a stateless record on a lost box: %+v; want moved to pi-3", r)
		}
	})
	t.Run("drain", func(t *testing.T) {
		fx, _ := statelessShopWorldOn(t, "code-r3-floor-drain", "edge", time.Now(), beats)
		stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-1", nil)
		if err != nil || len(stuck) != 0 {
			t.Fatalf("drainBox = %v, %v; want nothing stranded", stuck, err)
		}
		if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-3" || !r.FleetBoxMoved {
			t.Fatalf("a stateless record after the drain: %+v; want moved to pi-3", r)
		}
	})
}

// With no other box at the stateless runtime floor, the record is left:
// the relabel worker logs it, and the drain strands it, naming its app.
func TestStatelessMoveWithNoBoxAtTheRuntimeFloor(t *testing.T) {
	beats := map[string]string{"pi-1": release.StatelessRuntimeFloor, "pi-2": release.FleetBoxLabelFloor}
	t.Run("lost box", func(t *testing.T) {
		now := time.Now()
		fx, _ := statelessShopWorldOn(t, "code-r3-nofloor-lost", "edge", now, beats)
		piBeat(t, fx, "pi-1", true, now.Add(-21*time.Minute), release.StatelessRuntimeFloor)
		before := *shopRec(t, fx, "a.example.com")
		var logs bytes.Buffer
		restore := captureLogTo(&logs)
		err := fx.srv.RunFleetRelabelPass(context.Background(), now)
		restore()
		if err != nil {
			t.Fatal(err)
		}
		if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-1" || r.FleetBoxMoved || r.FleetBoxAt != before.FleetBoxAt {
			t.Fatalf("a stateless record moved below the runtime floor: %+v", r)
		}
		if !strings.Contains(logs.String(), "a.example.com") || !strings.Contains(logs.String(), "no box to move to") {
			t.Fatalf("no log line names the host left without a box:\n%s", logs.String())
		}
	})
	t.Run("drain", func(t *testing.T) {
		fx, reg := statelessShopWorldOn(t, "code-r3-nofloor-drain", "edge", time.Now(), beats)
		stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-1", nil)
		if err != nil || len(stuck) != 1 || stuck[0] != "shop" {
			t.Fatalf("drainBox = %v, %v; want shop stranded", stuck, err)
		}
		if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-1" {
			t.Fatalf("a refused drain moved a to %q", r.FleetBox)
		}
		if b := boxRow(t, reg, "pi-1"); b.DrainingSince != 0 {
			t.Fatal("a refused drain marked the box draining")
		}
	})
}

// One copy and no assignment: replica placement does nothing with the
// record, so the relabel is what moves it.
func TestOneCopyStatelessFailsOverWithoutAssignment(t *testing.T) {
	now := time.Now()
	fx, _ := statelessShopWorld(t, "code-r3-onecopy", "edge", now)
	piBeat(t, fx, "pi-1", true, now.Add(-21*time.Minute), release.FleetBoxLabelFloor)
	rec := *shopRec(t, fx, "a.example.com")
	if rec.ReplicaAssignment != nil {
		t.Fatalf("the record has an assignment: %+v", rec.ReplicaAssignment)
	}
	v, err := fx.srv.loadFleetViewAt(context.Background(), "pi", now)
	if err != nil {
		t.Fatal(err)
	}
	if action, err := fx.srv.replicaAction(rec, v, 1); err != nil || action.kind != replicaNone {
		t.Fatalf("replicaAction(one copy, no assignment) = %+v, %v; want nothing", action, err)
	}
	if err := fx.srv.RunFleetRelabelPass(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-2" || !r.FleetBoxMoved || r.ReplicaAssignment != nil {
		t.Fatalf("one-copy stateless record after the pass: %+v; want relabelled to pi-2, no assignment", r)
	}
}

// A manifest that cannot be read (the record's channel has no head) leaves
// the record where it is, logged with its host; the drain refuses it,
// naming its app.
func TestUnverifiableManifestLeavesTheRecord(t *testing.T) {
	now := time.Now()
	fx, reg := statelessShopWorld(t, "code-r3-unverifiable", "beta", now)
	piBeat(t, fx, "pi-1", true, now.Add(-21*time.Minute), release.FleetBoxLabelFloor)
	before := *shopRec(t, fx, "a.example.com")
	var logs bytes.Buffer
	restore := captureLogTo(&logs)
	err := fx.srv.RunFleetRelabelPass(context.Background(), now)
	restore()
	if err != nil {
		t.Fatal(err)
	}
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-1" || r.FleetBoxMoved || r.FleetBoxAt != before.FleetBoxAt {
		t.Fatalf("an unverifiable record moved: %+v", r)
	}
	if !strings.Contains(logs.String(), "a.example.com") || !strings.Contains(logs.String(), "manifest") {
		t.Fatalf("no log line names the host and its manifest:\n%s", logs.String())
	}

	piBeat(t, fx, "pi-1", true, time.Now(), release.FleetBoxLabelFloor)
	piBeat(t, fx, "pi-2", true, time.Now(), release.FleetBoxLabelFloor)
	stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-1", nil)
	if err != nil || len(stuck) != 1 || stuck[0] != "shop" {
		t.Fatalf("drainBox = %v, %v; want shop stranded", stuck, err)
	}
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-1" {
		t.Fatalf("a refused drain moved a to %q", r.FleetBox)
	}
	if b := boxRow(t, reg, "pi-1"); b.DrainingSince != 0 {
		t.Fatal("a refused drain marked the box draining")
	}
}

// M2 review P1 (Astra): a labelled unit-backed record stays on its box. The
// lost-box pass leaves it, and a drain strands its app by name, as every
// other record the platform cannot move.
func TestLostBoxAndDrainLeaveAUnitInPlace(t *testing.T) {
	unit := func(r *provision.Record) { r.FleetBox, r.Unit = "pi-1", "shop.service" }
	t.Run("lost box", func(t *testing.T) {
		fx, _, _ := fleetBoxWorld(t, "code-rl-unit-lost", "pi-1", "pi-2")
		putFleetRecord(t, fx, "shop", "a.example.com", unit)
		piBeat(t, fx, "pi-1", true, time.Now().Add(-21*time.Minute), release.FleetBoxLabelFloor)
		relabelPass(t, fx)
		if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-1" || r.FleetBoxMoved {
			t.Fatalf("a unit on a lost box: %+v; want left on pi-1", r)
		}
	})
	t.Run("drain", func(t *testing.T) {
		fx, _, reg := fleetBoxWorld(t, "code-rl-unit-drain", "pi-1", "pi-2")
		putFleetRecord(t, fx, "shop", "a.example.com", unit)
		stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-1", nil)
		if err != nil || len(stuck) != 1 || stuck[0] != "shop" {
			t.Fatalf("drainBox = %v, %v; want shop stranded", stuck, err)
		}
		if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-1" || r.FleetBoxMoved {
			t.Fatalf("a refused drain moved the unit: %+v", r)
		}
		if b := boxRow(t, reg, "pi-1"); b.DrainingSince != 0 {
			t.Fatal("a refused drain marked the box draining")
		}
	})
}

// #1008 T9 finding 2: a two-box fleet loses a box. After detach-box
// --terminated the records labelled to it stayed tied to it and answered
// 503: the worker skipped fleets with fewer than two active boxes. The
// worker now reads a one-box fleet whole when a detached box was ever
// labelled, and moves those records to the survivor, restore-required
// (R2). A record already on the survivor is not written.
func TestDetachedBoxRecordsMoveToTheSoleSurvivor(t *testing.T) {
	ctx := context.Background()
	fx, _, reg := fleetBoxWorld(t, "code-rl-sole", "pi-1", "pi-2")
	for _, h := range []string{"a.example.com", "b.example.com", "c.example.com"} {
		putFleetRecord(t, fx, "shop", h, nil)
	}
	labelOn(t, fx, reg, "a.example.com", "pi-1")
	labelOn(t, fx, reg, "b.example.com", "pi-2")
	labelOn(t, fx, reg, "c.example.com", "pi-2")
	if err := reg.SetFleetBoxStatus("pi", "pi-2", "detached"); err != nil { // the machine is gone
		t.Fatal(err)
	}
	now := time.Now()
	// The old gate: one active box is never Active.
	if v, err := fx.srv.loadFleetViewAt(ctx, "pi", now); err != nil || v.Active || v.Complete {
		t.Fatalf("plain view %+v, %v; want neither Active nor Complete", v, err)
	}
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = cs
	if err := fx.srv.fleetRelabelPass(ctx, now); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"b.example.com", "c.example.com"} {
		wantMovedTo(t, shopRec(t, fx, h), "pi-1")
	}
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-1" || r.FleetBoxMoved {
		t.Fatalf("a was already on the survivor and was rewritten: %+v", r)
	}
	if n := cs.recordPuts(); n != 2 {
		t.Fatalf("the pass wrote %d records; want 2", n)
	}
	// A second pass finds nothing to move.
	cs.reset()
	if err := fx.srv.fleetRelabelPass(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n := cs.recordPuts(); n != 0 {
		t.Fatalf("a second pass wrote %d records", n)
	}
}

// wantMovedTo fails unless rec is labelled box, assigned now, and marked
// moved, so it never starts empty there (R2).
func wantMovedTo(t *testing.T, rec *provision.Record, box string) {
	t.Helper()
	if rec.FleetBox != box {
		t.Fatalf("record %s labelled %q; want %q", rec.Host, rec.FleetBox, box)
	}
	at, err := time.Parse(time.RFC3339Nano, rec.FleetBoxAt)
	if err != nil || time.Since(at) > time.Minute {
		t.Fatalf("record %s assigned at %q (%v); want now", rec.Host, rec.FleetBoxAt, err)
	}
	if !rec.FleetBoxMoved {
		t.Fatalf("%s moved without FleetBoxMoved: it could start empty (R2)", rec.Host)
	}
}

// soleSurvivorWorld is pi-1 holding a and pi-2 holding b and c, both boxes
// marked labelled, each record labelled at its creation with mut applied
// (a rootfs record's runtime is fixed when it is created).
func soleSurvivorWorld(t *testing.T, code string, mut func(*provision.Record)) (*consoleFixture, string, *registry.Registry) {
	t.Helper()
	fx, token, reg := fleetBoxWorld(t, code, "pi-1", "pi-2")
	for _, b := range []string{"pi-1", "pi-2"} {
		if err := reg.MarkFleetBoxLabelled("pi", b, time.Now().UnixNano()); err != nil {
			t.Fatal(err)
		}
	}
	for h, box := range map[string]string{"a.example.com": "pi-1", "b.example.com": "pi-2", "c.example.com": "pi-2"} {
		putFleetRecord(t, fx, "shop", h, func(r *provision.Record) {
			r.FleetBox, r.FleetBoxAt = box, time.Now().UTC().Format(time.RFC3339Nano)
			if mut != nil {
				mut(r)
			}
		})
	}
	return fx, token, reg
}

// The detach doors move the detached box's records at once, under the
// lock they hold, with no worker pass, and answer as before.
func TestDetachDoorMovesTheDetachedBoxesRecords(t *testing.T) {
	for _, door := range []string{"api", "page"} {
		t.Run(door, func(t *testing.T) {
			fx, token, reg := soleSurvivorWorld(t, "code-rl-door-sole-"+door, nil)
			if door == "api" {
				if code, raw := detachAPI(t, fx, token, "pi-2", true); code != http.StatusOK || strings.TrimSpace(raw) != "{}" {
					t.Fatalf("API detach = %d %s; want 200 {}", code, raw)
				}
			} else {
				// The page cannot accept an instance with no known saved copy.
				saved := map[string]status.SavedCopy{}
				for _, h := range []string{"b.example.com", "c.example.com"} {
					saved[h] = status.SavedCopy{CreatedAt: shopRec(t, fx, h).CreatedAt, CheckedAt: time.Now()}
				}
				storeBeat(t, fx, "pi-1", "store", saved, nil)
				if body := detachPage(t, fx, "pi-2", true); !strings.Contains(body, "Detached pi/pi-2.") {
					t.Fatalf("page detach shows no confirmation:\n%s", body)
				}
			}
			if b := boxRow(t, reg, "pi-2"); b.Status != "detached" {
				t.Fatalf("box %+v; want detached", b)
			}
			for _, h := range []string{"b.example.com", "c.example.com"} {
				wantMovedTo(t, shopRec(t, fx, h), "pi-1")
			}
			if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-1" || r.FleetBoxMoved {
				t.Fatalf("a was rewritten: %+v", r)
			}
		})
	}
}

// The sole survivor is a destination only as chooseMoveDestination allows:
// a stale, draining, not-ready (for a rootfs record) or below-floor
// survivor takes nothing.
func TestSoleSurvivorMustBeAValidDestination(t *testing.T) {
	cases := []struct {
		name  string
		mut   func(*provision.Record)
		setup func(t *testing.T, fx *consoleFixture, reg *registry.Registry, now time.Time)
		log   string
	}{
		{name: "stale", setup: func(t *testing.T, fx *consoleFixture, reg *registry.Registry, now time.Time) {
			piBeat(t, fx, "pi-1", true, now.Add(-21*time.Minute), release.FleetRecordLabelFloor)
		}},
		{name: "draining", setup: func(t *testing.T, fx *consoleFixture, reg *registry.Registry, now time.Time) {
			if _, err := reg.SetFleetBoxDraining("pi", "pi-1", now.UnixNano()); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "rootfs not ready", mut: func(r *provision.Record) {
			alwaysOn := false
			r.Runtime, r.Hibernate = provision.RuntimeRootfsV1, &alwaysOn
		},
			setup: func(t *testing.T, fx *consoleFixture, reg *registry.Registry, now time.Time) {
				piBeat(t, fx, "pi-1", false, now, release.FleetRecordLabelFloor)
			}},
		{name: "below the label floor", log: "relabelling is paused",
			setup: func(t *testing.T, fx *consoleFixture, reg *registry.Registry, now time.Time) {
				piBeat(t, fx, "pi-1", true, now, "v0.32.0")
			}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now()
			fx, _, reg := soleSurvivorWorld(t, "code-rl-sole-bad-"+string(rune('a'+i)), tc.mut)
			if err := reg.SetFleetBoxStatus("pi", "pi-2", "detached"); err != nil {
				t.Fatal(err)
			}
			tc.setup(t, fx, reg, now)
			cs := newCountStore(fx.rel)
			fx.srv.cfg.Releases = cs
			var logs bytes.Buffer
			restore := captureLogTo(&logs)
			err := fx.srv.fleetRelabelPass(ctx, now)
			restore()
			if err != nil {
				t.Fatal(err)
			}
			if r := shopRec(t, fx, "b.example.com"); r.FleetBox != "pi-2" || r.FleetBoxMoved {
				t.Fatalf("b moved to an invalid survivor: %+v", r)
			}
			if n := cs.recordPuts(); n != 0 {
				t.Fatalf("the pass wrote %d records; want none", n)
			}
			if tc.log != "" && !strings.Contains(logs.String(), tc.log) {
				t.Fatalf("no %q line in the log:\n%s", tc.log, logs.String())
			}
		})
	}
}

// R3 across a detach: an always-on stateless record on a detached box moves
// to the sole survivor only when it runs the stateless runtime floor.
func TestDetachedStatelessRecordNeedsTheRuntimeFloor(t *testing.T) {
	for _, tc := range []struct {
		name, survivor string
		moves          bool
	}{
		{"survivor at the label floor", release.FleetBoxLabelFloor, false},
		{"survivor at the runtime floor", release.StatelessRuntimeFloor, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now()
			code := "code-r3-detached-stay"
			if tc.moves {
				code = "code-r3-detached-move"
			}
			fx, reg := statelessShopWorldOn(t, code, "edge", now,
				map[string]string{"pi-1": release.StatelessRuntimeFloor, "pi-2": tc.survivor})
			if err := reg.MarkFleetBoxLabelled("pi", "pi-1", now.UnixNano()); err != nil {
				t.Fatal(err)
			}
			if err := reg.SetFleetBoxStatus("pi", "pi-1", "detached"); err != nil {
				t.Fatal(err)
			}
			if err := fx.srv.fleetRelabelPass(context.Background(), now); err != nil {
				t.Fatal(err)
			}
			r := shopRec(t, fx, "a.example.com")
			if tc.moves {
				wantMovedTo(t, r, "pi-2")
			} else if r.FleetBox != "pi-1" || r.FleetBoxMoved {
				t.Fatalf("a stateless record moved below the runtime floor: %+v", r)
			}
		})
	}
}

// Request budget: a one-box fleet is read whole only when a detached box
// was labelled. Without one, a pass lists no records and writes none.
func TestOneBoxFleetReadsNoInventoryWithoutAGoneLabelledBox(t *testing.T) {
	for _, tc := range []struct {
		name   string
		second bool
	}{
		{"never had a second box", false},
		{"detached box never labelled", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code := "code-rl-onebox-lone"
			if tc.second {
				code = "code-rl-onebox-unlabelled"
			}
			fx, _, reg := fleetBoxWorld(t, code, "pi-1")
			putFleetRecord(t, fx, "shop", "a.example.com", nil)
			labelOn(t, fx, reg, "a.example.com", "pi-1")
			if tc.second {
				registerFleetBox(t, reg, "pi", "pi-2")
				if err := reg.SetFleetBoxStatus("pi", "pi-2", "detached"); err != nil {
					t.Fatal(err)
				}
				if b := boxRow(t, reg, "pi-2"); b.LabelledAt != 0 {
					t.Fatalf("pi-2 is labelled: %+v", b)
				}
			}
			cs := newCountStore(fx.rel)
			fx.srv.cfg.Releases = cs
			if err := fx.srv.fleetRelabelPass(context.Background(), time.Now()); err != nil {
				t.Fatal(err)
			}
			if n := cs.listsOf(provision.RecordsPrefix(fx.sqid, "shop"), provision.SidecarsPrefix(fx.sqid, "shop")); n != 0 {
				t.Fatalf("the pass listed shop's records %d times; want none", n)
			}
			if n := cs.recordPuts(); n != 0 {
				t.Fatalf("the pass wrote %d records; want none", n)
			}
		})
	}
}

func TestGoneLabelledBox(t *testing.T) {
	box := func(label, status string, labelledAt int64) registry.FleetBox {
		return registry.FleetBox{Fleet: "pi", Label: label, Status: status, LabelledAt: labelledAt}
	}
	for _, tc := range []struct {
		name  string
		boxes []registry.FleetBox
		want  bool
	}{
		{"one active, one detached labelled", []registry.FleetBox{box("pi-1", "active", 1), box("pi-2", "detached", 1)}, true},
		{"one active, one detached unlabelled", []registry.FleetBox{box("pi-1", "active", 1), box("pi-2", "detached", 0)}, false},
		{"two active, one detached labelled", []registry.FleetBox{box("pi-1", "active", 0), box("pi-2", "active", 0), box("pi-3", "detached", 1)}, false},
		{"none active", []registry.FleetBox{box("pi-1", "detached", 1), box("pi-2", "detached", 1)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := goneLabelledBox(tc.boxes); got != tc.want {
				t.Fatalf("goneLabelledBox = %v; want %v", got, tc.want)
			}
		})
	}
}

// Final review F1: a trashed app's unlabelled record is excused only when
// it could move (movableVerified ok) and another box could carry it. One
// that can never move (a system unit, which belongs to the machine; an
// unmanaged upstream address) would be lost with the drained machine: a
// restore brings it back unlabelled to a survivor that lacks it, and no
// pass labels it. It strands the drain, with nothing written.
func TestDrainRefusesATrashedAppsUnmovableUnlabelledRecord(t *testing.T) {
	cases := map[string]func(*provision.Record){
		"unit": func(r *provision.Record) { r.Unit = "blog.service" },
		"addr": func(r *provision.Record) { r.Addr = "127.0.0.1:9000" },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			fx, _, reg := fleetBoxWorld(t, "code-rl-trash-unmovable-"+name, "pi-1", "pi-2")
			placeBlog(t, fx)
			putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
			putFleetRecord(t, fx, "blog", "x.example.com", mut) // unlabelled, never movable
			if err := release.TrashApp(ctx, fx.rel, fx.sqid, "blog", "paul@keymail.dev", time.Now()); err != nil {
				t.Fatal(err)
			}
			if ok, _, err := fx.srv.movableVerified(ctx, *mustRecord(t, fx, "blog", "x.example.com")); ok || err != nil {
				t.Fatalf("movableVerified = %v, %v; the witness needs a record that cannot move", ok, err)
			}
			cs := newCountStore(fx.rel)
			fx.srv.cfg.Releases = cs
			stuck, err := fx.srv.drainBox(ctx, "pi", "pi-1", nil)
			if err != nil || !slices.Equal(stuck, []string{"blog"}) {
				t.Fatalf("drainBox = %v, %v; want blog stranded", stuck, err)
			}
			if n := cs.recordPuts(); n != 0 {
				t.Fatalf("a refused drain wrote %d records", n)
			}
			if b := boxRow(t, reg, "pi-1"); b.DrainingSince != 0 {
				t.Fatal("a refused drain marked the box draining")
			}
		})
	}
}

// mustRecord reads app's record of h.
func mustRecord(t *testing.T, fx *consoleFixture, app, h string) *provision.Record {
	t.Helper()
	rec, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, app, h)
	if err != nil {
		t.Fatalf("read %s/%s: %v", app, h, err)
	}
	return rec
}

// serialOf reads the bucket's serial.
func serialOf(t *testing.T, fx *consoleFixture) int64 {
	t.Helper()
	doc, _, err := release.ReadSerial(context.Background(), fx.rel)
	if err != nil {
		t.Fatalf("read serial: %v", err)
	}
	return doc.Serial
}

// Final review F2: a label move is a write the boxes consume, so it is
// announced (the serial is bumped) once the writes land, as the label
// door does; a survivor that is already running then drops or takes the
// routes at once rather than at its next instance pass. A pass that moves
// nothing does not bump. Each door that moves records: the worker, the
// drain and the detach doors.
func TestRelabelMovesBumpTheSerial(t *testing.T) {
	t.Run("worker", func(t *testing.T) {
		ctx := context.Background()
		now := time.Now()
		fx, _, _ := fleetBoxWorld(t, "code-rl-serial-worker", "pi-1", "pi-2")
		putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
		piBeat(t, fx, "pi-1", true, now.Add(-21*time.Minute), release.FleetBoxLabelFloor)
		before := serialOf(t, fx)
		if err := fx.srv.fleetRelabelPass(ctx, now); err != nil {
			t.Fatal(err)
		}
		wantMovedTo(t, shopRec(t, fx, "a.example.com"), "pi-2")
		moved := serialOf(t, fx)
		if moved <= before {
			t.Fatalf("a pass that moved a record left the serial at %d (before %d)", moved, before)
		}
		// The next pass has nothing to move: no announcement.
		if err := fx.srv.fleetRelabelPass(ctx, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		if got := serialOf(t, fx); got != moved {
			t.Fatalf("an idle pass bumped the serial: %d, was %d", got, moved)
		}
	})
	t.Run("drain", func(t *testing.T) {
		fx, _, _ := fleetBoxWorld(t, "code-rl-serial-drain", "pi-1", "pi-2")
		putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
		before := serialOf(t, fx)
		if stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-1", nil); err != nil || len(stuck) != 0 {
			t.Fatalf("drainBox = %v, %v", stuck, err)
		}
		wantMovedTo(t, shopRec(t, fx, "a.example.com"), "pi-2")
		if got := serialOf(t, fx); got <= before {
			t.Fatalf("a drain that moved a record left the serial at %d (before %d)", got, before)
		}
	})
	t.Run("detach", func(t *testing.T) {
		fx, token, _ := soleSurvivorWorld(t, "code-rl-serial-detach", nil)
		before := serialOf(t, fx)
		if code, raw := detachAPI(t, fx, token, "pi-2", true); code != http.StatusOK {
			t.Fatalf("API detach = %d %s", code, raw)
		}
		wantMovedTo(t, shopRec(t, fx, "b.example.com"), "pi-1")
		if got := serialOf(t, fx); got <= before {
			t.Fatalf("a detach that moved records left the serial at %d (before %d)", got, before)
		}
	})
	t.Run("cancelled context", func(t *testing.T) {
		// The writes landed before the caller's context ended (a detach
		// that timed out mid-plan): they are still announced.
		fx, _, reg := fleetBoxWorld(t, "code-rl-serial-cancel", "pi-1", "pi-2")
		putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
		if err := reg.MarkFleetBoxLabelled("pi", "pi-2", time.Now().UnixNano()); err != nil {
			t.Fatal(err)
		}
		before := serialOf(t, fx)
		ctx, cancel := context.WithCancel(context.Background())
		plan := []relabel{{rec: *shopRec(t, fx, "a.example.com"), to: "pi-2", reason: "test"}}
		cancel()
		if moved := fx.srv.writeRelabels(ctx, "pi", plan, time.Now()); moved != 1 {
			t.Fatalf("writeRelabels moved %d; want 1", moved)
		}
		if got := serialOf(t, fx); got <= before {
			t.Fatalf("a move under a cancelled context left the serial at %d (before %d)", got, before)
		}
	})
}

// TestDrainBoxHeldUnchanged: drainBox is drainBoxHeld under the fleet's
// lock (the drain tests above run through it), and a re-drain answers the
// first drain start rather than its own time.
func TestDrainBoxHeldUnchanged(t *testing.T) {
	fx, _, reg := fleetBoxWorld(t, "code-rl-held", "pi-1", "pi-2")
	piBeat(t, fx, "pi-2", true, time.Now(), release.FleetBoxLabelFloor)
	first := time.Now()
	unlock := fx.srv.lockFleet("pi")
	stuck, since, err := fx.srv.drainBoxHeld(context.Background(), "pi", "pi-1", first, nil)
	unlock()
	if err != nil || len(stuck) != 0 || since != first.UnixNano() || boxRow(t, reg, "pi-1").DrainingSince != since {
		t.Fatalf("first drain: %v %v %d", stuck, err, since)
	}
	unlock = fx.srv.lockFleet("pi")
	_, again, err := fx.srv.drainBoxHeld(context.Background(), "pi", "pi-1", first.Add(time.Hour), nil)
	unlock()
	if err != nil || again != since || boxRow(t, reg, "pi-1").DrainingSince != since {
		t.Fatalf("re-drain answered %d, want the first start %d (%v)", again, since, err)
	}
	if _, err := fx.srv.drainBox(context.Background(), "pi", "pi-1", nil); err != nil || boxRow(t, reg, "pi-1").DrainingSince != since {
		t.Fatalf("drainBox: %v", err)
	}
}

// TestManagedLostSuspicion is the relabel pass's half of lost-box
// confirmation (managed fleets 2c-lite Task 7): a managed ready box silent
// past fleetBoxLostAfter in a heartbeat listing read whole is stamped
// lost and the worker woken; nothing else is.
func TestManagedLostSuspicion(t *testing.T) {
	ctx := context.Background()
	generation := func(s *Server) uint64 {
		s.managedWorker.mu.Lock()
		defer s.managedWorker.mu.Unlock()
		return s.managedWorker.generation
	}
	fresh := func(g *lostRig, at time.Time, labels ...string) {
		for _, l := range labels {
			g.beat(l, at)
		}
	}
	t.Run("three boxes", func(t *testing.T) {
		g := newLostRig(t, 3)
		T := g.t0
		fresh(g, T.Add(19*time.Minute), "box-1", "box-3")
		g.relabel(T.Add(19 * time.Minute))
		if g.box("box-2").Lost != nil {
			t.Fatal("stamped at 19 minutes")
		}
		gen := generation(g.s)
		fresh(g, T.Add(21*time.Minute), "box-1", "box-3")
		g.relabel(T.Add(21 * time.Minute))
		b := g.box("box-2")
		if b.Lost == nil || !b.Lost.Since.Equal(T.Add(21*time.Minute)) || !b.Lost.LastSeen.Equal(T) || !b.NextCleanupAt.IsZero() || generation(g.s) == gen {
			t.Fatalf("21 minutes: %+v next %s", b.Lost, b.NextCleanupAt)
		}
		if g.box("box-1").Lost != nil || g.box("box-3").Lost != nil {
			t.Fatal("a reporting box was stamped")
		}
		if g.lookups() != 0 {
			t.Fatal("the relabel pass looked a machine up")
		}
		fresh(g, T.Add(22*time.Minute), "box-1", "box-2", "box-3")
		g.relabel(T.Add(22 * time.Minute))
		if g.box("box-2").Lost != nil {
			t.Fatal("a fresh heartbeat did not clear the suspicion")
		}
	})
	t.Run("listing incomplete", func(t *testing.T) {
		g := newLostRig(t, 3)
		T := g.t0
		fresh(g, T.Add(21*time.Minute), "box-1", "box-3")
		g.st.failList = "fleets/shop/status/"
		g.relabel(T.Add(21 * time.Minute))
		if g.box("box-2").Lost != nil {
			t.Fatal("stamped from a listing that was not whole")
		}
	})
	t.Run("one box", func(t *testing.T) {
		g := newLostRig(t, 1)
		g.relabel(g.t0.Add(21 * time.Minute))
		if g.box("box-1").Lost != nil {
			t.Fatal("a one-box fleet was stamped from no listing")
		}
		g.st.mu.Lock()
		lists := g.st.lists["fleets/shop/status/boxes/"]
		g.st.mu.Unlock()
		if lists != 0 {
			t.Fatalf("a one-box fleet's heartbeats were listed %d times", lists)
		}
	})
	t.Run("removals", func(t *testing.T) {
		g := newLostRig(t, 3)
		T := g.t0
		for _, label := range []string{"box-2", "box-3"} {
			d := T.UnixNano()
			if _, err := g.reg.SetFleetBoxDraining("shop", label, d); err != nil {
				t.Fatal(err)
			}
			unlock := g.s.lockFleet("shop")
			err := g.s.beginManagedRemovalHeld(ctx, g.box(label), managedRemovalMember, "member@example.com", d, nil, T)
			if err == nil && label == "box-3" {
				err = g.s.stopManagedRemoval(ctx, g.box(label), managedStopNoReport, T.Add(15*time.Minute))
			}
			unlock()
			if err != nil {
				t.Fatal(err)
			}
		}
		fresh(g, T.Add(21*time.Minute), "box-1")
		g.relabel(T.Add(21 * time.Minute))
		if g.box("box-2").Lost != nil {
			t.Fatal("a box with an active removal was stamped")
		}
		if l := g.box("box-3").Lost; l == nil || !l.LastSeen.Equal(T) {
			t.Fatal("a silent box whose removal stopped (draining) was not stamped", l)
		}
	})
	t.Run("confirmed is never cleared", func(t *testing.T) {
		g := newLostRig(t, 2)
		T := g.t0
		fresh(g, T.Add(21*time.Minute), "box-1")
		g.relabel(T.Add(21 * time.Minute))
		g.kill("box-2")
		g.pass(T.Add(21 * time.Minute))
		confirmed := g.box("box-2").Lost
		if confirmed == nil || confirmed.ConfirmedAt.IsZero() {
			t.Fatal("fixture: not confirmed", confirmed)
		}
		fresh(g, T.Add(22*time.Minute), "box-1", "box-2")
		g.relabel(T.Add(22 * time.Minute))
		if l := g.box("box-2").Lost; l == nil || !l.ConfirmedAt.Equal(confirmed.ConfirmedAt) {
			t.Fatal("a confirmed loss was cleared", l)
		}
	})
	t.Run("BYO fleet", func(t *testing.T) {
		g := newLostRig(t, 2)
		T := g.t0
		if _, err := g.reg.CreateFleet(registry.Fleet{Name: "byo", Account: "abc", Bucket: "byo-bucket"}); err != nil {
			t.Fatal(err)
		}
		for i, label := range []string{"byo-1", "byo-2"} {
			if err := g.reg.AddFleetBox(registry.FleetBox{Fleet: "byo", Label: label, TokenHash: strings.Repeat("b", 63) + fmt.Sprint(i)}); err != nil {
				t.Fatal(err)
			}
		}
		fresh(g, T.Add(21*time.Minute), "box-1", "box-2")
		reads := &countUpdates{sqlHandle: g.s.store.db, managed: true}
		g.s.store.db = reads
		g.relabel(T.Add(21 * time.Minute))
		g.s.store.db = reads.sqlHandle
		if reads.reads != 1 || reads.n != 0 {
			t.Fatalf("relabel pass: %d managed reads, %d writes (want 1 read, for shop only)", reads.reads, reads.n)
		}
	})
	t.Run("host claim", func(t *testing.T) {
		g := newLostRig(t, 3)
		g.s.cfg.HostClaim = true
		if err := g.s.RunFleetRelabelPass(ctx, g.t0.Add(21*time.Minute)); !errors.Is(err, errFleetRelabelHostClaim) {
			t.Fatal(err)
		}
		v := fleetView{Boxes: []fleetBoxView{{Label: "box-2"}}, HeartbeatsWhole: true}
		g.s.noteManagedLost(ctx, "shop", v, g.t0.Add(21*time.Minute))
		if g.box("box-2").Lost != nil {
			t.Fatal("stamped on a host-claim console")
		}
	})
}
