package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/status"
)

// Fleet box maintenance (#1900). The copies world (replicaPlacementWorld)
// is fleet pi with shop's a.example.com and b.example.com at two copies on
// pi-1 and pi-2; pi-3 joins as a spare that maintenance must not use.

func maintenanceURL(fx *consoleFixture, label, verb string) string {
	return fleetsURL(fx, fx.sqid) + "/pi/boxes/" + label + "/maintenance/" + verb
}

// maintenancePost is one maintenance door call: its status, its error
// sentence ("" on 200) and its decoded 200 body.
func maintenancePost(t *testing.T, fx *consoleFixture, token, label, verb string) (int, string, map[string]bool) {
	t.Helper()
	code, _, raw := rawAccept(t, http.MethodPost, maintenanceURL(fx, label, verb), token, `{}`)
	if code != http.StatusOK {
		return code, errorOf(t, raw), nil
	}
	out := map[string]bool{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("%s %s: %s: %v", verb, label, raw, err)
	}
	return code, "", out
}

// hubReading is a replicaHealth hook: every assigned copy of shop's two
// hosts is running, and serving unless its box is in sick.
func hubReading(fx *consoleFixture, sick map[string]bool) func(context.Context) (map[string]replicas.Snapshot, error) {
	return func(ctx context.Context) (map[string]replicas.Snapshot, error) {
		out := map[string]replicas.Snapshot{}
		for _, h := range []string{"a.example.com", "b.example.com"} {
			rec, err := provision.GetRecord(ctx, fx.rel, fx.sqid, "shop", h)
			if err != nil || rec.ReplicaAssignment == nil {
				continue
			}
			a := rec.ReplicaAssignment
			inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
			if err != nil {
				return nil, err
			}
			snap := replicas.Snapshot{Host: h, Account: fx.sqid, App: "shop", Incarnation: inc, Revision: a.Revision, Desired: a.Desired}
			for _, box := range a.Boxes {
				snap.Copies = append(snap.Copies, replicas.Copy{Host: h, Account: fx.sqid, App: "shop", Fleet: "pi", Box: box,
					Incarnation: inc, AssignmentRevision: a.Revision, State: copyStateRunning, Healthy: !sick[box]})
			}
			out[h] = snap
		}
		return out, nil
	}
}

// proveRetired records box's stop proof for host's copy, as the box does
// once the copy is gone (provision.RecordReplicaRetired).
func proveRetired(t *testing.T, fx *consoleFixture, host, box string) {
	t.Helper()
	rec := shopRec(t, fx, host)
	m, err := release.AuthorizedManifest(context.Background(), fx.rel, fx.pub, fx.sqid, "shop", map[string]string{"edge": "v1", "stable": "v2"}[rec.Channel])
	if err != nil {
		t.Fatal(err)
	}
	ctx, err := provision.WithReplicaAssignmentManifest(context.Background(), *rec, m)
	if err != nil {
		t.Fatal(err)
	}
	inc, _ := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if _, err := provision.RecordReplicaRetired(ctx, fx.rel, replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}, rec.ReplicaAssignment.Revision, box); err != nil {
		t.Fatal(err)
	}
}

func maintenanceRow(t *testing.T, fx *consoleFixture) *fleetMaintenance {
	t.Helper()
	m, err := fx.srv.store.fleetMaintenance(context.Background(), "pi")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// showMaintenance is pi's box label's maintenance in `carlos fleets show`.
func showMaintenance(t *testing.T, fx *consoleFixture, token, label string) *maintenanceProgress {
	t.Helper()
	code, _, raw := rawReq(t, http.MethodGet, fleetsURL(fx, fx.sqid)+"/pi", token, "")
	if code != http.StatusOK {
		t.Fatalf("show = %d %s", code, raw)
	}
	var out fleetShowReply
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	for _, b := range out.Boxes {
		if b.Label == label {
			return b.Maintenance
		}
	}
	t.Fatalf("show has no box %s: %s", label, raw)
	return nil
}

// TestMaintenanceRunsCopiesShortAndPutsThemBack is the copies path end to
// end: the start retires the box's copy of each record with no replacement
// on the spare, owes it, and keeps the box active and draining; a re-run
// is "already"; another box is refused; the end is refused while the box
// is silent, then clears the drain, drops the row and hands each record to
// ordinary placement, which refills it at its count (here the spare and the
// returned box are both free, so placement spreads them by load).
func TestMaintenanceRunsCopiesShortAndPutsThemBack(t *testing.T) {
	fx, token, reg := replicaPlacementWorld(t)
	relabelPass(t, fx)
	hosts := []string{"a.example.com", "b.example.com"}
	for _, h := range hosts {
		wantReplicaBoxes(t, fx, h, []string{"pi-1", "pi-2"}, nil)
	}
	registerFleetBox(t, reg, "pi", "pi-3")
	copiesBeat(t, fx, "pi-3", release.StatelessReplicasFloor, time.Now())
	fx.srv.replicaHealth = hubReading(fx, nil)

	code, msg, out := maintenancePost(t, fx, token, "pi-2", "start")
	if code != http.StatusOK || out["already"] {
		t.Fatalf("start = %d %q %v", code, msg, out)
	}
	for _, h := range hosts {
		wantReplicaBoxes(t, fx, h, []string{"pi-1"}, []string{"pi-2"})
	}
	m := maintenanceRow(t, fx)
	if m == nil || m.Label != "pi-2" || m.Phase != maintenanceStarted || m.DrainingSince == 0 || len(m.Owed) != 2 || len(m.Moves) != 0 {
		t.Fatalf("row after start: %+v", m)
	}
	if b := boxRow(t, reg, "pi-2"); b.Status != "active" || b.DrainingSince != m.DrainingSince {
		t.Fatalf("box after start: %+v; want active, draining since %d", b, m.DrainingSince)
	}
	if code, _, out := maintenancePost(t, fx, token, "pi-2", "start"); code != http.StatusOK || !out["already"] {
		t.Fatalf("second start = %d %v; want already", code, out)
	}
	if code, msg, _ := maintenancePost(t, fx, token, "pi-1", "start"); code != http.StatusConflict || msg != msgMaintenanceOther("pi", "pi-2") {
		t.Fatalf("start of another box = %d %q", code, msg)
	}
	if p := showMaintenance(t, fx, token, "pi-2"); p == nil || p.State != "emptying" || p.Copies != 2 || p.Instances != 0 {
		t.Fatalf("show while retiring: %+v", p)
	}

	// The box proves its copies stopped; no pass puts one on the spare.
	for _, h := range hosts {
		proveRetired(t, fx, h, "pi-2")
	}
	relabelPass(t, fx)
	relabelPass(t, fx)
	for _, h := range hosts {
		wantReplicaBoxes(t, fx, h, []string{"pi-1"}, nil)
	}
	// Empty needs the box's own word: a report after the start that holds
	// no instance route.
	hostingBeat(t, fx, "pi-2", 1)
	if p := showMaintenance(t, fx, token, "pi-2"); p == nil || p.State != "emptying" || p.Instances != 1 || p.Copies != 0 {
		t.Fatalf("show while the box still holds a route: %+v", p)
	}
	hostingBeat(t, fx, "pi-2", 0)
	if p := showMaintenance(t, fx, token, "pi-2"); p == nil || p.State != "empty" {
		t.Fatalf("show once empty: %+v", p)
	}
	if p := showMaintenance(t, fx, token, "pi-1"); p != nil {
		t.Fatalf("show puts maintenance on pi-1: %+v", p)
	}

	// The machine is stopped: the end waits for its report.
	copiesBeat(t, fx, "pi-2", release.StatelessReplicasFloor, time.Now().Add(-time.Hour))
	if code, msg, _ := maintenancePost(t, fx, token, "pi-2", "end"); code != http.StatusConflict || msg != msgMaintenanceSilent("pi", "pi-2") {
		t.Fatalf("end while silent = %d %q", code, msg)
	}
	if m := maintenanceRow(t, fx); m == nil || m.Phase != maintenanceStarted {
		t.Fatalf("a refused end changed the row: %+v", m)
	}
	copiesBeat(t, fx, "pi-2", release.StatelessReplicasFloor, time.Now())
	code, msg, out = maintenancePost(t, fx, token, "pi-2", "end")
	if code != http.StatusOK || out["pending"] {
		t.Fatalf("end = %d %q %v", code, msg, out)
	}
	for _, h := range hosts {
		a := shopRec(t, fx, h).ReplicaAssignment
		if a == nil || len(a.Boxes) != 2 || !a.Contains("pi-1") || len(a.Retiring) != 0 {
			t.Fatalf("%s after end: %+v; want two copies, one on pi-1", h, a)
		}
	}
	if m := maintenanceRow(t, fx); m != nil {
		t.Fatalf("row after end: %+v", m)
	}
	if b := boxRow(t, reg, "pi-2"); b.DrainingSince != 0 || b.Status != "active" {
		t.Fatalf("box after end: %+v", b)
	}
	if code, msg, _ := maintenancePost(t, fx, token, "pi-2", "end"); code != http.StatusConflict || msg != msgMaintenanceNotIn("pi", "pi-2") {
		t.Fatalf("second end = %d %q", code, msg)
	}
}

// TestMaintenanceTakesACopyOnlyWhileTheOthersServe: a copy waits while
// another copy of its record is not serving, or the hub cannot be read,
// and show names the app; once the hub says the rest serve, the next pass
// takes it.
func TestMaintenanceTakesACopyOnlyWhileTheOthersServe(t *testing.T) {
	fx, token, _ := replicaPlacementWorld(t)
	relabelPass(t, fx)
	hosts := []string{"a.example.com", "b.example.com"}
	fx.srv.replicaHealth = hubReading(fx, map[string]bool{"pi-1": true})
	if code, msg, _ := maintenancePost(t, fx, token, "pi-2", "start"); code != http.StatusOK {
		t.Fatalf("start = %d %q", code, msg)
	}
	for _, h := range hosts {
		wantReplicaBoxes(t, fx, h, []string{"pi-1", "pi-2"}, nil)
	}
	if m := maintenanceRow(t, fx); m == nil || len(m.Owed) != 0 {
		t.Fatalf("a held copy was owed: %+v", m)
	}
	if p := showMaintenance(t, fx, token, "pi-2"); p == nil || p.State != "emptying" || p.Copies != 2 || !slices.Equal(p.Waiting, []string{"shop"}) {
		t.Fatalf("show while held: %+v", p)
	}

	fx.srv.replicaHealth = func(context.Context) (map[string]replicas.Snapshot, error) {
		return nil, errors.New("hub down")
	}
	relabelPass(t, fx)
	for _, h := range hosts {
		wantReplicaBoxes(t, fx, h, []string{"pi-1", "pi-2"}, nil)
	}

	fx.srv.replicaHealth = hubReading(fx, nil)
	relabelPass(t, fx)
	for _, h := range hosts {
		wantReplicaBoxes(t, fx, h, []string{"pi-1"}, []string{"pi-2"})
	}
}

// TestMaintenanceMovesSinglesAndBack: a single-copy instance moves off the
// box at the start, recorded on the row, and back at the end; an instance
// with nowhere to go refuses the start with nothing written.
func TestMaintenanceMovesSinglesAndBack(t *testing.T) {
	fx, token, reg := fleetBoxWorld(t, "code-fm-single", "pi-1", "pi-2")
	placeBlog(t, fx)
	putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	putFleetRecord(t, fx, "blog", "b.example.com", func(r *provision.Record) {
		alwaysOn := false
		r.FleetBox, r.Runtime, r.Hibernate = "pi-1", provision.RuntimeRootfsV1, &alwaysOn
	})
	piBeat(t, fx, "pi-2", false, time.Now(), release.FleetBoxLabelFloor) // not rootfs-ready

	code, msg, _ := maintenancePost(t, fx, token, "pi-1", "start")
	if code != http.StatusConflict || msg != msgMaintenanceStuck("pi", "pi-1", []string{"blog"}) {
		t.Fatalf("start with a stranded record = %d %q", code, msg)
	}
	if m := maintenanceRow(t, fx); m != nil {
		t.Fatalf("a refused start left a row: %+v", m)
	}
	if b := boxRow(t, reg, "pi-1"); b.DrainingSince != 0 {
		t.Fatalf("a refused start drained the box: %+v", b)
	}

	piBeat(t, fx, "pi-2", true, time.Now(), release.FleetBoxLabelFloor)
	if code, msg, _ := maintenancePost(t, fx, token, "pi-1", "start"); code != http.StatusOK {
		t.Fatalf("start = %d %q", code, msg)
	}
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-2" {
		t.Fatalf("a after start: %+v", r)
	}
	m := maintenanceRow(t, fx)
	want := []string{provision.RecordKey(fx.sqid, "blog", "b.example.com"), provision.RecordKey(fx.sqid, "shop", "a.example.com")}
	slices.Sort(want)
	if m == nil || !slices.Equal(m.Moves, want) {
		t.Fatalf("row moves %+v; want %v", m, want)
	}
	if p := showMaintenance(t, fx, token, "pi-1"); p == nil || p.State != "emptying" || p.Instances != 0 {
		t.Fatalf("show before the box reports: %+v", p)
	}
	piBeat(t, fx, "pi-1", true, time.Now(), release.FleetBoxLabelFloor)
	if p := showMaintenance(t, fx, token, "pi-1"); p == nil || p.State != "empty" {
		t.Fatalf("show after the moves: %+v", p)
	}

	// Back from a resize: not rootfs-ready yet, then ready.
	piBeat(t, fx, "pi-1", false, time.Now(), release.FleetBoxLabelFloor)
	if code, msg, _ := maintenancePost(t, fx, token, "pi-1", "end"); code != http.StatusConflict || msg != msgMaintenanceRootfs("pi", "pi-1") {
		t.Fatalf("end before rootfs is ready = %d %q", code, msg)
	}
	piBeat(t, fx, "pi-1", true, time.Now(), "v0.0.1")
	if code, msg, _ := maintenancePost(t, fx, token, "pi-1", "end"); code != http.StatusConflict || msg != msgMaintenanceNotReady("pi", "pi-1", "v0.0.1") {
		t.Fatalf("end below the label floor = %d %q", code, msg)
	}
	piBeat(t, fx, "pi-1", true, time.Now(), release.FleetBoxLabelFloor)
	if code, msg, out := maintenancePost(t, fx, token, "pi-1", "end"); code != http.StatusOK || out["pending"] {
		t.Fatalf("end = %d %q %v", code, msg, out)
	}
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-1" {
		t.Fatalf("a after end: %+v", r)
	}
	if r, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "blog", "b.example.com"); err != nil || r.FleetBox != "pi-1" {
		t.Fatalf("b after end: %+v, %v", r, err)
	}
	if m := maintenanceRow(t, fx); m != nil {
		t.Fatalf("row after end: %+v", m)
	}
	if b := boxRow(t, reg, "pi-1"); b.DrainingSince != 0 {
		t.Fatalf("box after end: %+v", b)
	}
}

// TestMaintenanceResumes: a start that crashed after its row and before
// its drain mark is finished by the pass; an ending whose put-back could
// not land is finished by the pass once it can; a detached box's row is
// dropped.
func TestMaintenanceResumes(t *testing.T) {
	fx, token, reg := fleetBoxWorld(t, "code-fm-resume", "pi-1", "pi-2")
	putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-2" })
	ctx := context.Background()
	if _, inserted, err := fx.srv.store.insertFleetMaintenance(ctx, fleetMaintenance{Fleet: "pi", Label: "pi-1", Account: fx.sqid,
		Phase: maintenanceStarted, StartedAt: time.Now().UnixNano(), StartedBy: "test",
		Moves: []string{provision.RecordKey(fx.sqid, "shop", "a.example.com")}}); err != nil || !inserted {
		t.Fatalf("insert: %v %v", inserted, err)
	}
	relabelPass(t, fx)
	m := maintenanceRow(t, fx)
	if b := boxRow(t, reg, "pi-1"); b.DrainingSince == 0 || m == nil || m.DrainingSince != b.DrainingSince {
		t.Fatalf("pass did not finish the start: box %+v row %+v", b, m)
	}

	// An ending that could not move a back yet (pi-1 silent): the pass
	// leaves it, then finishes it once pi-1 reports.
	if err := fx.srv.store.setFleetMaintenancePhase(ctx, m, maintenanceEnding); err != nil {
		t.Fatal(err)
	}
	piBeat(t, fx, "pi-1", true, time.Now().Add(-time.Hour), release.FleetRecordLabelFloor)
	relabelPass(t, fx)
	if m := maintenanceRow(t, fx); m == nil || len(m.Moves) != 1 {
		t.Fatalf("the pass finished an ending on a silent box: %+v", m)
	}
	piBeat(t, fx, "pi-1", true, time.Now(), release.FleetRecordLabelFloor)
	relabelPass(t, fx)
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-1" {
		t.Fatalf("a after the pass: %+v", r)
	}
	if m := maintenanceRow(t, fx); m != nil {
		t.Fatalf("row after the pass finished the ending: %+v", m)
	}
	if b := boxRow(t, reg, "pi-1"); b.DrainingSince != 0 {
		t.Fatalf("box after the ending: %+v", b)
	}

	// A detached box's maintenance goes with it.
	if code, msg, _ := maintenancePost(t, fx, token, "pi-1", "start"); code != http.StatusOK {
		t.Fatalf("start = %d %q", code, msg)
	}
	if err := reg.SetFleetBoxStatus("pi", "pi-1", "detached"); err != nil {
		t.Fatal(err)
	}
	relabelPass(t, fx)
	if m := maintenanceRow(t, fx); m != nil {
		t.Fatalf("a detached box kept its row: %+v", m)
	}
	if code, msg, _ := maintenancePost(t, fx, token, "pi-1", "start"); code != http.StatusConflict || msg != msgMaintenanceDetached("pi", "pi-1") {
		t.Fatalf("start of a detached box = %d %q", code, msg)
	}
}

// TestMaintenanceRefusedOnAHostClaimConsole: like the drain.
func TestMaintenanceRefusedOnAHostClaimConsole(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-fm-claims", "pi-1", "pi-2")
	fx.srv.cfg.HostClaim = true
	for _, verb := range []string{"start", "end"} {
		if code, msg, _ := maintenancePost(t, fx, token, "pi-1", verb); code != http.StatusConflict || msg != msgMaintenanceClaims {
			t.Fatalf("%s on a host-claim console = %d %q", verb, code, msg)
		}
	}
}

// TestFleetListShowsMaintenance: the ls wire carries the box in maintenance.
func TestFleetListShowsMaintenance(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-fm-ls", "pi-1", "pi-2")
	if code, msg, _ := maintenancePost(t, fx, token, "pi-1", "start"); code != http.StatusOK {
		t.Fatalf("start = %d %q", code, msg)
	}
	code, _, raw := rawReq(t, http.MethodGet, fleetsURL(fx, fx.sqid), token, "")
	if code != http.StatusOK {
		t.Fatalf("ls = %d %s", code, raw)
	}
	var out struct{ Fleets []fleetWire }
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range out.Fleets {
		for _, b := range f.Boxes {
			got[b.Label] = b.Maintenance
		}
	}
	if !got["pi-1"] || got["pi-2"] {
		t.Fatalf("ls maintenance = %v; want pi-1 only", got)
	}
}

// hostingBeat is box's heartbeat now in the copies world, holding n
// instance routes.
func hostingBeat(t *testing.T, fx *consoleFixture, box string, n int) {
	t.Helper()
	b := status.Box{Label: box, GeneratedAt: time.Now(), Routes: status.RouteCounts{Resident: n},
		Metrics: &status.BoxMetrics{Release: release.StatelessReplicasFloor, PrevRelease: "none", RootfsReady: true}}
	if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/pi/"), b); err != nil {
		t.Fatal(err)
	}
}

// copiesWorldWithSpare is the copies world after its first pass (both
// records on pi-1 and pi-2), with pi-3 joined as a spare.
func copiesWorldWithSpare(t *testing.T) (*consoleFixture, string, func(string) *provision.Record) {
	t.Helper()
	fx, token, reg := replicaPlacementWorld(t)
	relabelPass(t, fx)
	registerFleetBox(t, reg, "pi", "pi-3")
	copiesBeat(t, fx, "pi-3", release.StatelessReplicasFloor, time.Now())
	return fx, token, func(h string) *provision.Record { return shopRec(t, fx, h) }
}

// TestMaintenanceKeepsAnOwedRecordAtNMinusOne (both reviews' P1, round 1):
// once maintenance took a record's copy, losing another of its boxes
// places a copy elsewhere up to n-1, never leaving it empty; and no fleet
// drain runs while a box is in maintenance.
func TestMaintenanceKeepsAnOwedRecordAtNMinusOne(t *testing.T) {
	fx, token, _ := copiesWorldWithSpare(t)
	fx.srv.replicaHealth = hubReading(fx, nil)
	if code, msg, _ := maintenancePost(t, fx, token, "pi-2", "start"); code != http.StatusOK {
		t.Fatalf("start = %d %q", code, msg)
	}
	wantReplicaBoxes(t, fx, "a.example.com", []string{"pi-1"}, []string{"pi-2"})

	code, _, raw := rawAccept(t, http.MethodPost, drainURL(fx, "pi-1"), token, `{}`)
	if code != http.StatusConflict || errorOf(t, raw) != msgMaintenanceOther("pi", "pi-2") {
		t.Fatalf("drain during maintenance = %d %s", code, raw)
	}

	copiesBeat(t, fx, "pi-1", release.StatelessReplicasFloor, time.Now().Add(-time.Hour))
	relabelPass(t, fx)
	for _, h := range []string{"a.example.com", "b.example.com"} {
		rec := shopRec(t, fx, h)
		if a := rec.ReplicaAssignment; a == nil || !slices.Equal(a.Boxes, []string{"pi-3"}) || a.Desired != 2 {
			t.Fatalf("%s after pi-1 was lost: %+v; want one copy on pi-3 at count 2", h, a)
		}
	}
}

// TestMaintenanceHeldCopyStillRepairsAroundIt (Fable P2-1/P2-2, Astra
// P2-5): while the copy on the box waits for the rest of its app, a lost
// box elsewhere is still replaced, and a lowered count is still written.
func TestMaintenanceHeldCopyStillRepairsAroundIt(t *testing.T) {
	fx, token, _ := copiesWorldWithSpare(t)
	fx.srv.replicaHealth = hubReading(fx, map[string]bool{"pi-1": true})
	if code, msg, _ := maintenancePost(t, fx, token, "pi-2", "start"); code != http.StatusOK {
		t.Fatalf("start = %d %q", code, msg)
	}
	wantReplicaBoxes(t, fx, "a.example.com", []string{"pi-1", "pi-2"}, nil)
	copiesBeat(t, fx, "pi-1", release.StatelessReplicasFloor, time.Now().Add(-time.Hour))
	relabelPass(t, fx)
	for _, h := range []string{"a.example.com", "b.example.com"} {
		wantReplicaBoxes(t, fx, h, []string{"pi-2", "pi-3"}, []string{"pi-1"})
	}
	if code, out := copiesPut(t, fx, token, `{"copies":1}`); code != 200 {
		t.Fatalf("lower the count: %d %s", code, out)
	}
	relabelPass(t, fx)
	for _, h := range []string{"a.example.com", "b.example.com"} {
		if a := shopRec(t, fx, h).ReplicaAssignment; a != nil && len(a.Boxes) > a.Desired {
			t.Fatalf("%s after the count was lowered: %+v", h, a)
		}
	}
}

// TestMaintenanceEndingOwnsOnlyItsDrain (Astra P1-3, Fable P2-3/P2-4): an
// ending clears the start's drain once; a drain set afterwards survives
// every pass and nothing goes back to the box; a start during an ending
// is refused.
func TestMaintenanceEndingOwnsOnlyItsDrain(t *testing.T) {
	fx, token, reg := fleetBoxWorld(t, "code-fm-own", "pi-1", "pi-2")
	putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	if code, msg, _ := maintenancePost(t, fx, token, "pi-1", "start"); code != http.StatusOK {
		t.Fatalf("start = %d %q", code, msg)
	}
	ctx := context.Background()
	m := maintenanceRow(t, fx)
	if err := fx.srv.store.setFleetMaintenancePhase(ctx, m, maintenanceEnding); err != nil {
		t.Fatal(err)
	}
	// The box is silent: the pass leaves the ending alone.
	piBeat(t, fx, "pi-1", true, time.Now().Add(-time.Hour), release.FleetRecordLabelFloor)
	relabelPass(t, fx)
	if code, msg, _ := maintenancePost(t, fx, token, "pi-1", "start"); code != http.StatusConflict || msg != msgMaintenanceOther("pi", "pi-1") {
		t.Fatalf("start during an ending = %d %q", code, msg)
	}
	// Someone drains the box again before the ending runs: the clear is
	// conditional on the start's own mark, so it does not clear this one.
	since := boxRow(t, reg, "pi-1").DrainingSince
	if ok, err := reg.ClearFleetBoxDraining("pi", "pi-1", since); err != nil || !ok {
		t.Fatalf("clear: %v %v", ok, err)
	}
	if _, err := reg.SetFleetBoxDraining("pi", "pi-1", time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	other := boxRow(t, reg, "pi-1").DrainingSince
	piBeat(t, fx, "pi-1", true, time.Now(), release.FleetRecordLabelFloor)
	relabelPass(t, fx)
	relabelPass(t, fx)
	if got := boxRow(t, reg, "pi-1").DrainingSince; got != other {
		t.Fatalf("a later drain was cleared: %d, want %d", got, other)
	}
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-2" {
		t.Fatalf("a went back to a draining box: %+v", r)
	}
}

// TestMaintenanceEndRefusedOnAPausedFleet (Fable P2-5).
func TestMaintenanceEndRefusedOnAPausedFleet(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-fm-paused", "pi-1", "pi-2", "pi-3")
	putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	if code, msg, _ := maintenancePost(t, fx, token, "pi-1", "start"); code != http.StatusOK {
		t.Fatalf("start = %d %q", code, msg)
	}
	piBeat(t, fx, "pi-3", true, time.Now(), "v0.0.1")
	code, msg, _ := maintenancePost(t, fx, token, "pi-1", "end")
	if code != http.StatusConflict || msg != (&fleetPausedError{fleet: "pi", box: "pi-3", rel: "v0.0.1"}).Error() {
		t.Fatalf("end on a paused fleet = %d %q", code, msg)
	}
}

// TestMaintenanceOwedSingleCopyIsNotPinnedToALostBox (Fable round 2,
// P2-B): an owed record lowered to one copy whose only box is lost gets a
// copy on a spare, not an empty assignment.
func TestMaintenanceOwedSingleCopyIsNotPinnedToALostBox(t *testing.T) {
	fx, token, _ := copiesWorldWithSpare(t)
	fx.srv.replicaHealth = hubReading(fx, nil)
	if code, msg, _ := maintenancePost(t, fx, token, "pi-2", "start"); code != http.StatusOK {
		t.Fatalf("start = %d %q", code, msg)
	}
	wantReplicaBoxes(t, fx, "a.example.com", []string{"pi-1"}, []string{"pi-2"})
	if code, out := copiesPut(t, fx, token, `{"copies":1}`); code != 200 {
		t.Fatalf("lower the count: %d %s", code, out)
	}
	copiesBeat(t, fx, "pi-1", release.StatelessReplicasFloor, time.Now().Add(-time.Hour))
	relabelPass(t, fx)
	a := shopRec(t, fx, "a.example.com").ReplicaAssignment
	if a == nil || !slices.Equal(a.Boxes, []string{"pi-3"}) {
		t.Fatalf("a after its only box was lost: %+v; want its copy on pi-3", a)
	}
}

// TestMaintenanceEndHandsCopiesToOrdinaryPlacement (Astra round 2, P1-1
// ending): the end is one pass, so a record whose copy on the box is still
// retiring (no stop proof yet) is placed as usual from then on: losing its
// survivor puts a copy on the spare, not nowhere, and no row is left.
func TestMaintenanceEndHandsCopiesToOrdinaryPlacement(t *testing.T) {
	fx, token, _ := copiesWorldWithSpare(t)
	fx.srv.replicaHealth = hubReading(fx, nil)
	if code, msg, _ := maintenancePost(t, fx, token, "pi-2", "start"); code != http.StatusOK {
		t.Fatalf("start = %d %q", code, msg)
	}
	wantReplicaBoxes(t, fx, "a.example.com", []string{"pi-1"}, []string{"pi-2"})
	copiesBeat(t, fx, "pi-2", release.StatelessReplicasFloor, time.Now())
	if code, msg, out := maintenancePost(t, fx, token, "pi-2", "end"); code != http.StatusOK || out["pending"] {
		t.Fatalf("end = %d %q %v", code, msg, out)
	}
	if m := maintenanceRow(t, fx); m != nil {
		t.Fatalf("row after the end's one pass: %+v", m)
	}
	copiesBeat(t, fx, "pi-1", release.StatelessReplicasFloor, time.Now().Add(-time.Hour))
	relabelPass(t, fx)
	for _, h := range []string{"a.example.com", "b.example.com"} {
		if a := shopRec(t, fx, h).ReplicaAssignment; a == nil || !a.Contains("pi-3") {
			t.Fatalf("%s after its survivor was lost: %+v; want a copy on pi-3", h, a)
		}
	}
}
