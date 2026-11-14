package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

	code, _, raw := rawReq(t, http.MethodPost, drainURL(fx, "pi-1"), token, `{}`)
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
	if code, _, raw := rawReq(t, http.MethodPost, drainURL(fx, "pi-1"), token, `{}`); code != http.StatusOK {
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
			stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-1")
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

// drainedPi1 is a world where pi-1 held a.example.com and was drained: its
// record is on pi-2 and pi-1 is draining.
func drainedPi1(t *testing.T, code string) (*consoleFixture, string, *registry.Registry) {
	t.Helper()
	fx, token, reg := fleetBoxWorld(t, code, "pi-1", "pi-2")
	putFleetRecord(t, fx, "shop", "a.example.com", nil)
	labelOn(t, fx, reg, "a.example.com", "pi-1")
	wantLabel(t, shopRec(t, fx, "a.example.com"), "pi-1")
	if code, _, raw := rawReq(t, http.MethodPost, drainURL(fx, "pi-1"), token, `{}`); code != http.StatusOK {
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
	code, _, raw := rawReq(t, http.MethodPost, fleetsURL(fx, fx.sqid)+"/pi/boxes/"+label+"/detach", token, body)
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
	code, _, raw := rawReq(t, http.MethodPost, drainURL(fx, "pi-1"), token, `{}`)
	if code != http.StatusConflict || errorOf(t, raw) != claimFleetDrainUnsupportedMsg {
		t.Fatalf("drain on a host-claim console = %d %s", code, raw)
	}
	if _, err := fx.srv.drainBox(context.Background(), "pi", "pi-1"); !errors.Is(err, errFleetDrainHostClaim) {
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
	stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-1")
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
		stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-1")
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
		stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-1")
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
	stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-1")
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
		stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-1")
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
